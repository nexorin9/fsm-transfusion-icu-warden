// Command fsm-warden — inject.go is the M4 red-team sample injector
// subcommand (one of the five subcommands assembled in task #13).
//
// Usage:
//
//	fsm-warden inject --domain transfusion \
//	                  --kinds premature,missing,out_of_order \
//	                  --n 50 --seed 20260708 \
//	                  --out samples/injected.jsonl
//
// Writes a JSONL event stream to --out that is engineered to provoke
// exactly the declared violation kinds when re-played through the
// FSM engine. The companion `replay` and `benchmark/run_benchmark.py`
// subcommands consume the same stream; reproducibility is anchored
// on --seed (default 20260708 = round #43's run date).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fsm-warden/engine/internal/inject"
)

type injectOptions struct {
	domain string
	kinds  []inject.Kind
	n      int
	seed   int64
	out    string
	quiet  bool
}

func runInject(argv []string) error {
	fs := flag.NewFlagSet("inject", flag.ContinueOnError)
	domain := fs.String("domain", "transfusion", "transfusion or icu")
	kindsCSV := fs.String("kinds", "premature,missing,out_of_order", "comma-separated violation kinds to inject")
	n := fs.Int("n", 5, "samples per kind (default 5)")
	seed := fs.Int64("seed", inject.DefaultSeed, "deterministic seed (default 20260708)")
	out := fs.String("out", "", "output JSONL path (required)")
	quiet := fs.Bool("quiet", false, "suppress human-readable report (JSONL only)")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("--out is required")
	}
	kinds, err := parseKinds(*kindsCSV)
	if err != nil {
		return err
	}
	opts := injectOptions{
		domain: *domain,
		kinds:  kinds,
		n:      *n,
		seed:   *seed,
		out:    *out,
		quiet:  *quiet,
	}
	return executeInject(opts)
}

func parseKinds(csv string) ([]inject.Kind, error) {
	parts := strings.Split(csv, ",")
	out := make([]inject.Kind, 0, len(parts))
	for _, p := range parts {
		k := inject.Kind(strings.TrimSpace(p))
		if k == "" {
			continue
		}
		// accept canonical kinds only
		switch k {
		case inject.KindPremature, inject.KindMissing, inject.KindOutOfOrder:
			out = append(out, k)
		default:
			return nil, fmt.Errorf("unknown kind %q (supported: premature, missing, out_of_order)", k)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one kind is required (--kinds)")
	}
	return out, nil
}

func executeInject(opts injectOptions) error {
	cfg := inject.Config{
		Kinds:  opts.kinds,
		PerKind: opts.n,
		Domain: opts.domain,
		Out:    opts.out,
		Seed:   opts.seed,
	}
	inj, err := inject.New(cfg)
	if err != nil {
		return fmt.Errorf("init injector: %w", err)
	}
	res, err := inj.Run()
	if err != nil {
		return fmt.Errorf("inject: %w", err)
	}
	if !opts.quiet {
		w := io.Writer(os.Stderr)
		inject.WriteResultReport(w, res)
	}
	return nil
}
