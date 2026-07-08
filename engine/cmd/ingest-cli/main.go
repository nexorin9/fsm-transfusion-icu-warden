// ingest-cli is a minimal JSONL → event-stream decoder used in the
// early e2e fixtures and as a smoke test for downstream tasks. It
// prints "events=N bad=M lines=L" to stdout, which the e2e shell
// scripts grep for. Once task #13 introduces the full fsm-warden
// binary, ingest-cli remains as a debug aid.
//
// As of task #3 the CLI also accepts `--adapter <path>` (and
// `--watch-dir <dir> + --watch-interval <dur>`) so the e2e
// adapter fixture can compare canonical outputs across vendors
// without rebuilding the binary for each new vendor file.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

func main() {
	in := flag.String("in", "", "path to JSONL input (default: stdin)")
	outBad := flag.String("bad-log", "", "optional path for bad-lines log")
	adapterPath := flag.String("adapter", "", "optional path to vendor adapter JSON")
	watchDir := flag.String("watch-dir", "", "if set, watch this directory and reload adapter on file change")
	watchInterval := flag.Duration("watch-interval", 250*time.Millisecond, "polling interval for --watch-dir")
	printStats := flag.Bool("stats", false, "print loader stats to stderr after the run")
	flag.Parse()

	// Loader: either explicit --adapter or a watcher-driven directory.
	loader := ingest.NewLoader(strings.TrimSpace(*watchDir), *watchInterval)
	defer loader.Close()

	// Resolution order:
	//   1. --adapter (explicit file) — load once.
	//   2. --watch-dir — start watcher, pick newest initially.
	//   3. neither — nil loader, decoder runs in raw canonical mode.
	switch {
	case *adapterPath != "":
		if err := loader.LoadFromFile(*adapterPath); err != nil {
			fmt.Fprintf(os.Stderr, "ingest-cli: adapter load failed: %v\n", err)
			os.Exit(2)
		}
	case *watchDir != "":
		if err := loader.LoadFromDir(); err != nil {
			fmt.Fprintf(os.Stderr, "ingest-cli: watch-dir load failed: %v\n", err)
			os.Exit(2)
		}
	}

	cur := loader.Current()

	// Stream the input through the adapter (if any), then through the
	// decoder. Output is in the canonical Event shape regardless of
	// whether an adapter was applied — which is the whole point.
	var src io.Reader = os.Stdin
	if *in != "" && *in != "-" {
		f, err := os.Open(*in)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ingest-cli: open %s: %v\n", *in, err)
			os.Exit(2)
		}
		defer f.Close()
		src = f
	}

	var events, bad, lines int
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20) // 1 MiB cap
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		lines++
		raw := line
		if cur != nil {
			out, err := cur.Apply(raw)
			if err != nil {
				bad++
				fmt.Fprintf(os.Stderr, "adapter error: %v (line: %s)\n", err, string(raw))
				continue
			}
			raw = out
		}
		var ev ingest.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			bad++
			if *outBad != "" {
				_ = appendBadLine(*outBad, raw, err)
			}
			continue
		}
		events++
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "ingest-cli: scan: %v\n", err)
		os.Exit(2)
	}
	// Backward-compatible output: "events=N bad=M lines=L" — e2e shell
	// scripts grep for this exact shape.
	fmt.Printf("events=%d bad=%d lines=%d\n", events, bad, lines)

	if *printStats {
		if stats, err := loader.MarshalStats(); err == nil {
			fmt.Fprintln(os.Stderr, string(stats))
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
}

// appendBadLine mirrors the decoder's BadLinesLog persistence so the
// adapter-applied-then-bad path also produces an audit trail.
func appendBadLine(path string, raw []byte, err error) error {
	f, err2 := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err2 != nil {
		return err2
	}
	defer f.Close()
	_, err2 = fmt.Fprintf(f, "adapter-applied-then-bad err=%q raw=%s\n", err.Error(), string(raw))
	return err2
}