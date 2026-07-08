// Command fsm-warden is the main CLI entry point for the engine.
// It owns the router across the five subcommands assembled in task
// #13 (M9 CLI 入口):
//
//	replay    — run the FSM over a JSONL event stream, emit per-bucket
//	            violation summary as JSONL. Used by benchmark runner.
//	render    — generate dist/timeline.json + dist/timeline.html
//	            (Mermaid fallback) + sync to web/dist/. M5.
//	inject    — red-team sample injector (premature / missing / out_of_order).
//	            M4 companion to replay.
//	evidence  — export flying-inspection evidence pack (JSON-LD + PDF +
//	            SM3 chain + ZIP). Also `evidence verify` for tamper-check.
//	rules     — `rules reload` (hot-swap rule file), `rules status`
//	            (per-loader snapshot), `rules which` (resolve path).
//
// Usage:
//
//	fsm-warden replay --in samples.jsonl --domain transfusion \
//	                  --rules rules/transfusion.default.json \
//	                  --format json --quiet
//
//	fsm-warden inject --domain transfusion \
//	                  --kinds premature,missing,out_of_order \
//	                  --n 50 --out samples/injected.jsonl
//
//	fsm-warden evidence --in samples/injected.jsonl \
//	                    --domain transfusion \
//	                    --out evidence.jsonld.zip
//
//	fsm-warden evidence verify --in evidence.jsonld.zip
//
//	fsm-warden rules reload --rules rules/transfusion.GD.json
//
// The output of `replay` is one record per (encounter_id, domain)
// bucket of the form:
//
//	{"sample_id": "<encounter_id>", "domain": "transfusion",
//	 "predicted_kinds": ["premature", "missing"], "violations": N}
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "replay":
		if err := runReplay(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "replay:", err)
			os.Exit(1)
		}
	case "render":
		if err := runRender(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "render:", err)
			os.Exit(1)
		}
	case "inject":
		if err := runInject(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "inject:", err)
			os.Exit(1)
		}
	case "evidence":
		if err := runEvidence(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "evidence:", err)
			os.Exit(1)
		}
	case "rules":
		if err := runRules(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "rules:", err)
			os.Exit(1)
		}
	case "-h", "--help", "help":
		usage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "fsm-warden — clinical event stream FSM (M9 CLI)")
	fmt.Fprintln(w, "subcommands:")
	fmt.Fprintln(w, "  replay    run the FSM over a JSONL event stream")
	fmt.Fprintln(w, "    --province_id GD   replay under both DEFAULT and GD rules, write diff_report.json (M7)")
	fmt.Fprintln(w, "  render    render dist/timeline.json + dist/timeline.html (M5)")
	fmt.Fprintln(w, "  inject    generate red-team sample stream (premature/missing/out_of_order) (M4)")
	fmt.Fprintln(w, "  evidence  export flying-inspection evidence pack ZIP (M6)")
	fmt.Fprintln(w, "    verify  re-walk SM3 chain to detect tampering")
	fmt.Fprintln(w, "  rules     rule hot-reload / status / which (M7)")
	fmt.Fprintln(w, "    reload  hot-swap the rule file")
	fmt.Fprintln(w, "    status  print per-loader JSON snapshot")
	fmt.Fprintln(w, "    which   resolve rule file path for (domain, province_id)")
}

// resolveProjectPath walks up from the current working directory
// until it finds an ancestor that contains BOTH an `engine/`
// directory and a `rules/` directory (those are uniquely project-
// root markers — `engine/` has only `web/`). It then returns the
// relPath anchored at that project root. If no project root is
// found, it returns relPath relative to cwd unchanged.
//
// This makes the subcommand work whether invoked via the pre-built
// binary at the project root, via `go run` from `engine/`, or from
// any nested working directory (e.g. a test that cd's into
// `engine/internal/fsm`).
func resolveProjectPath(relPath string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return relPath
	}
	dir := cwd
	for i := 0; i < 6; i++ {
		enginePath := filepath.Join(dir, "engine")
		rulesPath := filepath.Join(dir, "rules")
		engineInfo, engineErr := os.Stat(enginePath)
		rulesInfo, rulesErr := os.Stat(rulesPath)
		if engineErr == nil && engineInfo.IsDir() && rulesErr == nil && rulesInfo.IsDir() {
			return filepath.Join(dir, relPath)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join(cwd, relPath)
}
