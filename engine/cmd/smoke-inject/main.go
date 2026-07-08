// Command smoke-inject is a tiny dev tool that runs the M4 injector
// with a small fixed configuration and writes the JSONL stream to
// stdout / a file. It exists so the benchmark harness (Python) and
// the cross-stack integration test can consume a real red-team
// sample without first having to build the full Go binary.
//
// Usage:
//
//	go run ./cmd/smoke-inject -out /tmp/smoke.jsonl -plans /tmp/plans.json
//
// Defaults to 3 kinds × 5 samples = 15 plans, seed=20260708 (so the
// output is byte-stable across re-runs).
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsm-warden/engine/internal/inject"
)

func main() {
	out := flag.String("out", "/tmp/smoke-inject.jsonl", "output JSONL path")
	plans := flag.String("plans", "", "optional plans.json path (default: alongside out as <basename>.plans.json)")
	perKind := flag.Int("per-kind", 5, "samples per kind")
	seed := flag.Int64("seed", 20260708, "deterministic seed")
	domain := flag.String("domain", "transfusion", "transfusion or icu")
	flag.Parse()

	if *plans == "" {
		base := strings.TrimSuffix(*out, filepath.Ext(*out))
		*plans = base + ".plans.json"
	}

	cfg := inject.Config{
		Out:     *out,
		PerKind: *perKind,
		Seed:    *seed,
		Domain:  *domain,
	}
	in, err := inject.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inject.New:", err)
		os.Exit(1)
	}
	res, err := in.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Run:", err)
		os.Exit(1)
	}
	if err := inject.WritePlansJSON(*plans, res.Plans); err != nil {
		fmt.Fprintln(os.Stderr, "WritePlansJSON:", err)
		os.Exit(1)
	}
	inject.WriteResultReport(os.Stdout, res)
	fmt.Fprintf(os.Stdout, "plans written: %s\n", *plans)
}
