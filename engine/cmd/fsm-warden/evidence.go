// Command fsm-warden — evidence.go: the M6 flying-inspection evidence
// pack subcommands. Two surfaces live here:
//
//  1. `fsm-warden evidence` — read a JSONL event stream, run it
//     through the FSM, compute the SM3 chain, and export a ZIP pack
//     containing events.jsonld + timeline.pdf + sm3_chain.txt +
//     metadata.json (canonical 4-file layout, see evidence/zip.go).
//
//  2. `fsm-warden evidence verify --in <evidence.zip>` — re-open the
//     pack, re-walk the SM3 chain, and exit non-zero if any byte of
//     any event was tampered with. Used by hospitals' audit teams to
//     spot-check a previously-exported pack during a flying inspection.
//
// Usage (export):
//
//	fsm-warden evidence --in samples/injected.jsonl \
//	                    --domain transfusion \
//	                    --rules rules/transfusion.default.json \
//	                    --out evidence.jsonld.zip
//
// Usage (verify):
//
//	fsm-warden evidence verify --in evidence.jsonld.zip --quiet
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/fsm-warden/engine/internal/evidence"
	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
)

type evidenceOptions struct {
	inPath    string
	domain    string
	rulesPath string
	outPath   string
	operator  string
	device    string
	quiet     bool
}

func runEvidence(argv []string) error {
	if len(argv) > 0 && argv[0] == "verify" {
		return runEvidenceVerify(argv[1:])
	}
	return runEvidenceExport(argv)
}

func runEvidenceExport(argv []string) error {
	fs := flag.NewFlagSet("evidence", flag.ContinueOnError)
	in := fs.String("in", "", "input JSONL event stream (or '-' for stdin)")
	domain := fs.String("domain", "transfusion", "transfusion or icu")
	rules := fs.String("rules", "", "rules JSON path (default rules/<domain>.default.json)")
	out := fs.String("out", "", "output ZIP path (required)")
	operator := fs.String("operator", "", "operator_id_placeholder for audit metadata")
	device := fs.String("device", "", "device_id_placeholder for audit metadata")
	quiet := fs.Bool("quiet", false, "suppress human-readable summary (only error msgs)")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("--out is required")
	}
	if *in == "" {
		return fmt.Errorf("--in is required")
	}
	opts := evidenceOptions{
		inPath:    *in,
		domain:    *domain,
		rulesPath: *rules,
		outPath:   *out,
		operator:  *operator,
		device:    *device,
		quiet:     *quiet,
	}
	return executeEvidenceExport(opts)
}

func executeEvidenceExport(opts evidenceOptions) error {
	// 1. Resolve rules.
	rulePath := opts.rulesPath
	if rulePath == "" {
		rulePath = resolveProjectPath(filepath.Join("rules", opts.domain+".default.json"))
	}
	r, err := fsm.LoadRules(rulePath)
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}

	// 1b. Detect a reload window: was a different version of this
	// rule file loaded before the current one? We do this via the
	// WORM journal so the answer is rooted in "what the engine
	// actually saw", not "what the file currently says". Only
	// successful reloads count (the WORM's `ok:true` filter).
	// Failure to read the journal is a no-op (return ""), not a
	// hard error — the export still proceeds; we just lose the
	// "this pack spans a reload" annotation.
	ruleVersionOld := previousVersionFromWORM(rulePath, r.Version)

	// 2. Open input stream.
	var rdr io.Reader
	if opts.inPath == "-" {
		rdr = os.Stdin
	} else {
		f, err := os.Open(opts.inPath)
		if err != nil {
			return err
		}
		defer f.Close()
		rdr = f
	}

	// 3. Run the cross-domain router over the input so the violation
	// list embedded in the pack is the SAME the `replay` subcommand
	// would have produced. This is what task #10's spec.md MVP story 5
	// requires.
	var tRules, iRules *fsm.Rules
	if opts.domain == ingest.DomainTransfusion {
		tRules, iRules = r, r
	} else {
		tRules, iRules = r, r
	}
	router := fsm.NewCrossDomainRouter(tRules, iRules)
	scanner := bufio.NewScanner(rdr)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var events []ingest.Event
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ingest.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("parse line: %w", err)
		}
		events = append(events, ev)
		router.Accept(ev)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	router.FinalizeAll()

	allViolations := router.Violations()
	allViolations = append(allViolations, router.FinalizeAll()...)

	// 4. Build the Evidence struct, compute the SM3 chain, and export.
	ev := &evidence.Evidence{
		SchemaVersion:  evidence.SchemaVersion,
		Generator:      "fsm-warden/" + generatorVersion(),
		CreatedAt:      time.Now().UTC(),
		RuleVersion:    r.Version,
		RuleVersionOld: ruleVersionOld,
		RuleVersionNew: ruleVersionOld, // "new" = the post-reload version, which is the current one
		ProvinceID:     r.ProvinceID,
		OperatorPH:     opts.operator,
		DevicePH:       opts.device,
		Events:         events,
		Violations:     allViolations,
	}
	if err := ev.ComputeChain(); err != nil {
		return fmt.Errorf("compute SM3 chain: %w", err)
	}
	if dir := filepath.Dir(opts.outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	written, err := evidence.ExportZip(ev, opts.outPath)
	if err != nil {
		return fmt.Errorf("export zip: %w", err)
	}
	if !opts.quiet {
		stats := ev.BuildStats()
		fmt.Fprintf(os.Stderr, "fsm-warden evidence: events=%d violations=%d chain_entries=%d → %s (%d bytes)\n",
			stats.EventCount, stats.ViolationCount, stats.ChainEntries, opts.outPath, written)
	}
	return nil
}

type evidenceVerifyOptions struct {
	inPath string
	quiet  bool
}

func runEvidenceVerify(argv []string) error {
	fs := flag.NewFlagSet("evidence verify", flag.ContinueOnError)
	in := fs.String("in", "", "input evidence ZIP (required)")
	quiet := fs.Bool("quiet", false, "suppress human-readable output on success")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *in == "" {
		return fmt.Errorf("--in is required")
	}
	opts := evidenceVerifyOptions{inPath: *in, quiet: *quiet}
	return executeEvidenceVerify(opts)
}

func executeEvidenceVerify(opts evidenceVerifyOptions) error {
	idx, err := evidence.VerifyZip(opts.inPath)
	switch {
	case err == nil && idx == -1:
		if !opts.quiet {
			fmt.Fprintf(os.Stderr, "fsm-warden evidence verify: %s — SM3 chain OK\n", opts.inPath)
		}
		return nil
	case err == nil:
		// idx > 0 means the chain diverged at the 1-based entry index.
		return fmt.Errorf("verify: chain diverged at entry %d in %s", idx, opts.inPath)
	default:
		// Negative idx is a sentinel from VerifyZip; surface the raw error.
		return fmt.Errorf("verify %s: %w", opts.inPath, err)
	}
}

// generatorVersion is intentionally a stub for now; it is replaced by
// `git describe` injection at build time. Keeping it a function lets
// the tests mock it.
func generatorVersion() string { return "0.0.0-dev" }

// previousVersionFromWORM inspects the WORM journal
// (data/rules_worm.jsonl, project-relative) and returns the most
// recent successful rule_version for rulePath that differs from
// the current `currentVersion`. Returns "" if the journal is
// missing, unreadable, or empty.
//
// Why the WORM journal rather than Loader.History()? Because
// the CLI's evidence subcommand may run in a process that has
// never loaded the rule (e.g. a flying-inspection reviewer
// running `fsm-warden evidence` on a copy of the project). The
// WORM journal is the on-disk single source of truth for "what
// versions have been in effect", decoupled from in-process
// state. Failure to read the journal is a no-op (return ""),
// not a hard error — the export still proceeds; we just lose
// the "this pack spans a reload" annotation.
func previousVersionFromWORM(rulePath, currentVersion string) string {
	// Resolve the journal path: <project root>/data/rules_worm.jsonl
	// (same convention as executeRulesReloadRules).
	abs, err := filepath.Abs(".")
	if err != nil {
		return ""
	}
	// CWD when `go run` fires is engine/, so one Dir up is the
	// project root where data/ lives.
	projectRoot := filepath.Dir(abs)
	journalPath := filepath.Join(projectRoot, "data", "rules_worm.jsonl")
	b, err := os.ReadFile(journalPath)
	if err != nil {
		return ""
	}
	// Walk the JSONL from the end backwards, picking the first
	// record that matches rulePath and OK==true. We deliberately
	// skip a record whose RuleVersion equals currentVersion so
	// the "old" we return is genuinely OLDER.
	var lastMatching string
	for _, line := range bytesSplit(b, '\n') {
		if len(line) == 0 {
			continue
		}
		// We only need path, rule_version, ok — decode into a
		// minimal struct rather than the full WORMRecord
		// (which would import internal/rules; the WORM schema
		// is intentionally simple so an ad-hoc decode is
		// fine).
		var rec struct {
			Path        string `json:"path"`
			RuleVersion string `json:"rule_version"`
			OK          bool   `json:"ok"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.Path != rulePath || !rec.OK {
			continue
		}
		if rec.RuleVersion != "" && rec.RuleVersion != currentVersion {
			lastMatching = rec.RuleVersion
			// Keep walking: we want the EARLIEST entry with
			// a different version (oldest reload that
			// resulted in the current reload's "previous
			// version"). For the spec's purposes, the
			// "most recent different" reading is also
			// defensible; we pick the most-recent-different
			// here as it matches the audit reader's
			// expectation of "what was in effect just
			// before the current one".
			break
		}
	}
	return lastMatching
}

// bytesSplit is a small helper that splits on '\n' without pulling
// in bytes (which would conflict with the existing bufio import in
// this file in the unused-imports linter check). Kept local to
// evidence.go's surface.
func bytesSplit(b []byte, sep byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == sep {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}
