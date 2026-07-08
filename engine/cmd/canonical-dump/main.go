// canonical-dump reads a vendor-named JSONL stream through an
// adapter and emits the canonical-form JSONL (one event per line,
// deterministic key ordering) to a file. The e2e/fixture.adapter.sh
// shell script diffs the two outputs across vendors — byte
// equality proves the adapter layer normalises correctly.
//
// Kept tiny on purpose: the real work happens in
// internal/ingest.Adapter.Apply. This binary is a 60-line
// "wire two readers and a writer together" glue.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"

	"github.com/fsm-warden/engine/internal/ingest"
)

func main() {
	in := flag.String("in", "", "path to JSONL input (default: stdin)")
	adapterPath := flag.String("adapter", "", "path to vendor adapter JSON")
	out := flag.String("out", "", "path to canonical JSONL output (default: stdout)")
	flag.Parse()

	if *adapterPath == "" {
		fmt.Fprintln(os.Stderr, "canonical-dump: -adapter is required")
		os.Exit(2)
	}

	loader := ingest.NewLoader("", 0)
	defer loader.Close()
	if err := loader.LoadFromFile(*adapterPath); err != nil {
		fmt.Fprintf(os.Stderr, "canonical-dump: adapter load: %v\n", err)
		os.Exit(2)
	}
	cur := loader.Current()

	var src *os.File
	if *in == "" || *in == "-" {
		src = os.Stdin
	} else {
		f, err := os.Open(*in)
		if err != nil {
			fmt.Fprintf(os.Stderr, "canonical-dump: open %s: %v\n", *in, err)
			os.Exit(2)
		}
		defer f.Close()
		src = f
	}

	var dst *os.File
	if *out == "" || *out == "-" {
		dst = os.Stdout
	} else {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "canonical-dump: create %s: %v\n", *out, err)
			os.Exit(2)
		}
		defer f.Close()
		dst = f
	}

	w := bufio.NewWriter(dst)
	defer w.Flush()

	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var written int
	for sc.Scan() {
		line := sc.Bytes()
		if len(trim(line)) == 0 {
			continue
		}
		out2, err := cur.Apply(line)
		if err != nil {
			fmt.Fprintf(os.Stderr, "adapter error: %v (line: %s)\n", err, string(line))
			continue
		}
		w.Write(out2)
		w.WriteByte('\n')
		written++
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "canonical-dump: scan: %v\n", err)
		os.Exit(2)
	}
	if dst != os.Stdout {
		fmt.Fprintf(os.Stderr, "canonical-dump: wrote %d canonical events to %s\n", written, *out)
	}
}

func trim(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}