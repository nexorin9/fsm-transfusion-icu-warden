// gen-composite generates the samples/transfusion.injected_complex.jsonl
// regression fixture (task #26 step 3). It is intentionally a tiny
// CLI rather than a flag on the main `inject` subcommand — composite
// injection is a red-team regression surface, not a user-facing
// feature, so we keep it on its own entry point.
//
// Usage: gen-composite <out_jsonl_path> [--per-strategy N] [--seed N]
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/fsm-warden/engine/internal/inject"
)

func main() {
	out := flag.String("out", "", "output JSONL path (required)")
	per := flag.Int("per-strategy", 13, "samples per composite strategy")
	seed := flag.Int64("seed", inject.DefaultSeed, "deterministic seed")
	domain := flag.String("domain", "transfusion", "transfusion or icu")
	flag.Parse()

	if *out == "" {
		fmt.Fprintln(os.Stderr, "--out is required")
		os.Exit(2)
	}
	ci, err := inject.NewComposite(inject.CompositeConfig{
		Out:         *out,
		PerStrategy: *per,
		Seed:        *seed,
		Domain:      *domain,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "init: %v\n", err)
		os.Exit(1)
	}
	res, err := ci.Run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d events across %d samples to %s\n", res.EventsWritten, len(res.Plans), *out)
	plansPath := *out + ".plans.json"
	if err := inject.WriteCompositePlansJSON(plansPath, res.Plans); err == nil {
		fmt.Printf("plans: %s\n", plansPath)
	}
}
