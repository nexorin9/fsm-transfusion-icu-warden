// Command fsm-warden — replay.go: the M7 / M9 subcommand that runs
// the FSM over a JSONL event stream and emits violation buckets.
//
// Two execution modes are supported:
//
//  1. Single-rule mode (legacy default).
//
//     fsm-warden replay --in samples.jsonl --domain transfusion \
//                       --rules rules/transfusion.default.json
//
//     Loads one rule file, replays the stream, emits one record per
//     (encounter_id, domain) bucket. Used by the benchmark runner
//     (benchmark/run_benchmark.py) and the CI smoke test.
//
//  2. Province-diff mode (task #33).
//
//     fsm-warden replay --in samples.jsonl --domain transfusion \
//                       --province_id GD --diff_out dist/diff_report.json
//
//     Loads BOTH the default rule file and the province-specific
//     rule file via the ProvinceRouter, replays the same event stream
//     twice, computes the symmetric violation-set diff via the rules
//     package, and writes dist/diff_report.json with OnlyNew /
//     OnlyOld / Both buckets + KindDelta. This is the "stricter
//     province rules catch more" story from spec MVP #6 / #7 — IT
//     can run it on a copy of last month's events to see which
//     violations the new 广东 protocol would have flagged.
//
// When --province_id is set, the per-bucket JSONL output is built
// from the province rule's run (so callers get one consistent record
// stream). The diff_report.json is written in addition, never
// replacing the per-bucket output.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	rulespkg "github.com/fsm-warden/engine/internal/rules"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// replayOptions is the parsed form of the `replay` subcommand flags.
// Kept private (lowercase) because nothing outside this file should
// depend on the field layout.
type replayOptions struct {
	inPath     string
	domain     string
	rulesPath  string
	provinceID string
	diffOut    string
	quiet      bool
	format     string
}

// replayResult is the raw return value of a single replay pass —
// the parsed events + the union of all violations the FSM (and the
// router's FinalizeAll) emitted. The CLI uses encounterFor to map
// patient placeholders to encounter IDs when bucketing the
// violations for output.
type replayResult struct {
	eventsProcessed int
	encounterFor    map[string]string // patient_placeholder -> encounter_id
	violations      []violation.Violation
}

func runReplay(argv []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	in := fs.String("in", "", "input JSONL file (or '-' for stdin)")
	domain := fs.String("domain", "transfusion", "transfusion or icu")
	rules := fs.String("rules", "", "rules JSON path (default: rules/<domain>.default.json — auto-resolved against project root)")
	provinceID := fs.String("province_id", "", "optional province tag (e.g. GD) — when set, replay runs under both default and province rules and writes a diff_report.json")
	diffOut := fs.String("diff_out", "", "diff report output path (default: dist/diff_report.json when --province_id is set)")
	quiet := fs.Bool("quiet", false, "suppress human-readable output (JSONL only)")
	format := fs.String("format", "json", "output format: json (default) or text")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *in == "" {
		return fmt.Errorf("--in is required")
	}
	opts := replayOptions{
		inPath:     *in,
		domain:     *domain,
		rulesPath:  *rules,
		provinceID: *provinceID,
		diffOut:    *diffOut,
		quiet:      *quiet,
		format:     *format,
	}
	return executeReplay(opts)
}

// executeReplay orchestrates the single-rule and province-diff modes.
// The logic is intentionally linear: load rules → replay once →
// (optional) reload under province rules → diff → emit. Each step
// is wrapped in its own helper so unit tests can exercise individual
// steps without standing up a full CLI invocation.
func executeReplay(opts replayOptions) error {
	// Resolve the default rule path once. Province path is derived
	// from the ProvinceRouter below.
	defaultRulePath := opts.rulesPath
	if defaultRulePath == "" {
		defaultRulePath = resolveProjectPath(filepath.Join("rules", opts.domain+".default.json"))
	}

	// Province mode is opt-in: empty --province_id means "just run
	// the default rules" — preserves backward compatibility with
	// the benchmark runner and the e2e scripts that pre-date task
	// #33.
	if opts.provinceID == "" {
		res, err := runReplayOnce(opts.domain, defaultRulePath, opts.inPath)
		if err != nil {
			return err
		}
		emitReplayBuckets(res, opts.quiet, opts.format, os.Stdout)
		return nil
	}

	// Province-diff mode: replay under both rule sets.
	router := rulespkg.NewProvinceRouter(filepath.Dir(defaultRulePath))
	defaultLoader, err := router.Get(opts.domain, "DEFAULT")
	if err != nil {
		return fmt.Errorf("load default rules: %w", err)
	}
	provinceLoader, err := router.Get(opts.domain, opts.provinceID)
	if err != nil {
		return fmt.Errorf("load %s rules: %w", opts.provinceID, err)
	}

	// The router's Get() loaded from disk; we just want the in-memory
	// *fsm.Rules for each loader. Both loaders already populated
	// their History entries on first load, so the evidence留痕
	// requirement (task #34) is partially satisfied as a side effect.
	defaultPath := defaultLoader.CurrentPath()
	provincePath := provinceLoader.CurrentPath()

	defaultRes, err := runReplayOnce(opts.domain, defaultPath, opts.inPath)
	if err != nil {
		return fmt.Errorf("default replay: %w", err)
	}
	provinceRes, err := runReplayOnce(opts.domain, provincePath, opts.inPath)
	if err != nil {
		return fmt.Errorf("%s replay: %w", opts.provinceID, err)
	}

	// Per-bucket output is emitted from the province run — that is
	// the "as if we had switched to the new province protocol"
	// view. Callers that want the default run's buckets can run
	// with --province_id="" (the single-rule mode above).
	emitReplayBuckets(provinceRes, opts.quiet, opts.format, os.Stdout)

	// Compute the diff and write it.
	defaultVer, _ := defaultLoader.CurrentVersion()
	provinceVer, _ := provinceLoader.CurrentVersion()
	rep := rulespkg.DiffViolations(
		defaultVer+"@DEFAULT",
		provinceVer+"@"+opts.provinceID,
		defaultRes.violations,
		provinceRes.violations,
	)
	rep.FromProvince = "DEFAULT"
	rep.ToProvince = opts.provinceID

	diffPath := opts.diffOut
	if diffPath == "" {
		diffPath = resolveProjectPath(filepath.Join("dist", "diff_report.json"))
	}
	if err := writeDiffReport(diffPath, rep, defaultRes, provinceRes); err != nil {
		return fmt.Errorf("write diff report: %w", err)
	}
	if !opts.quiet {
		fmt.Fprintf(os.Stderr, "fsm-warden replay: diff only_new=%d only_old=%d both=%d (written to %s)\n",
			rep.Counts["only_new"], rep.Counts["only_old"], rep.Counts["both"], diffPath)
	}
	return nil
}

// runReplayOnce loads the rule file at rulePath, opens inPath (or
// stdin when inPath == "-"), runs every event through the cross-
// domain router, and returns the accumulated violations. Used by
// both single-rule mode and province-diff mode (the latter calls it
// twice, once per rule set).
func runReplayOnce(domain, rulePath, inPath string) (*replayResult, error) {
	r, err := fsm.LoadRules(rulePath)
	if err != nil {
		return nil, fmt.Errorf("load rules: %w", err)
	}

	var rdr io.Reader
	if inPath == "-" {
		rdr = os.Stdin
	} else {
		f, err := os.Open(inPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		rdr = f
	}
	scanner := bufio.NewScanner(rdr)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	// Build the router with the right rule set per domain. Mirrors
	// the pre-#33 logic exactly so the diff comparison stays clean.
	var tRules, iRules *fsm.Rules
	if domain == ingest.DomainTransfusion {
		tRules = r
		iRules = r
	} else {
		iRules = r
		tRules = r
	}
	router := fsm.NewCrossDomainRouter(tRules, iRules)

	encounterFor := map[string]string{}
	n := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ingest.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		if ev.PatientPH != "" && ev.EncounterID != "" {
			encounterFor[ev.PatientPH] = ev.EncounterID
		}
		router.Accept(ev)
		n++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	// Collect: union of mid-stream violations + Finalize-time missing.
	all := append([]violation.Violation(nil), router.Violations()...)
	all = append(all, router.FinalizeAll()...)
	return &replayResult{
		eventsProcessed: n,
		encounterFor:    encounterFor,
		violations:      all,
	}, nil
}

// emitReplayBuckets is the legacy per-bucket output: one JSONL
// record per (encounter_id, domain) pair, with the set of predicted
// violation kinds and a total count. Kept verbatim from the pre-#33
// main.go implementation so the benchmark runner and existing e2e
// scripts do not have to change.
func emitReplayBuckets(res *replayResult, quiet bool, format string, w io.Writer) {
	type bucket struct {
		kinds  map[string]int
		count  int
		domain string
	}
	buckets := map[string]*bucket{}

	add := func(v violation.Violation) {
		key := ""
		if eid, ok := res.encounterFor[v.PatientPH]; ok && eid != "" {
			key = eid
		} else if v.PatientPH != "" {
			key = v.PatientPH
		} else {
			key = "_no_routing_key_"
		}
		fullKey := key + "|" + v.Domain
		b, ok := buckets[fullKey]
		if !ok {
			b = &bucket{kinds: map[string]int{}, domain: v.Domain}
			buckets[fullKey] = b
		}
		b.kinds[string(v.Kind)]++
		b.count++
	}
	for _, v := range res.violations {
		add(v)
	}

	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b := buckets[k]
		sid := k[:len(k)-len(b.domain)-1]
		kindList := make([]string, 0, len(b.kinds))
		for kn := range b.kinds {
			kindList = append(kindList, kn)
		}
		sort.Strings(kindList)
		rec := map[string]any{
			"sample_id":       sid,
			"domain":          b.domain,
			"predicted_kinds": kindList,
			"violations":      b.count,
		}
		if err := json.NewEncoder(w).Encode(rec); err != nil {
			fmt.Fprintln(os.Stderr, "encode:", err)
			return
		}
	}
	if !quiet && format == "text" {
		fmt.Fprintf(os.Stderr, "fsm-warden replay: routed %d events, %d buckets, %d total violations\n",
			res.eventsProcessed, len(buckets), len(res.violations))
	}
}

// writeDiffReport persists the diff to disk as JSON. The wrapper
// around the bare DiffReport adds a few "audit metadata" fields
// (events_processed, file paths used) that the React Flow dashboard
// and the flying-inspection reviewers want to see at a glance, but
// which are not part of the pure mathematical diff.
//
// Output shape:
//
//	{
//	  "events_processed": 7,
//	  "default": { "rules_path": "...", "violation_count": 4 },
//	  "province": { "province_id": "GD", "rules_path": "...", "violation_count": 5 },
//	  "diff": { "from_version": ..., "to_version": ..., "only_new": [...], "only_old": [...], "both": [...], "counts": {...}, "kind_delta": {...} }
//	}
func writeDiffReport(path string, rep rulespkg.DiffReport, defaultRes, provinceRes *replayResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	wrapper := map[string]any{
		"events_processed": defaultRes.eventsProcessed,
		"default": map[string]any{
			"rules_path":      "transfusion.default.json (DEFAULT)",
			"violation_count": len(defaultRes.violations),
		},
		"province": map[string]any{
			"province_id":     rep.ToProvince,
			"rules_path":      "transfusion." + rep.ToProvince + ".json",
			"violation_count": len(provinceRes.violations),
		},
		"diff": rep,
	}
	b, err := json.MarshalIndent(wrapper, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
