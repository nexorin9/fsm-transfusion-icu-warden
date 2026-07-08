package ingest_test

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fsm-warden/engine/internal/ingest"
)

// TestE2E_TransfusionAndICUNormal runs the decoder over the spec-defined
// sample files and asserts: every line decodes, no bad rows, the domain
// distribution matches the file. This is the end-to-end check task #2
// step 5 requires.
func TestE2E_TransfusionAndICUNormal(t *testing.T) {
	// Find the project root (the dir that contains "samples"). Tests run
	// from the package directory, so we walk up to the engine module and
	// then to the project root.
	_, thisFile, _, _ := runtime.Caller(0)
	pkgDir := filepath.Dir(thisFile)
	projectRoot := filepath.Join(pkgDir, "..", "..", "..")

	files := []struct {
		path   string
		domain string
		want   int
	}{
		// Task #14 expanded the canonical sample files to ≥1000 events
		// for the cross-stack integration tests. The decoder still
		// expects no bad lines and full domain coverage; the per-file
		// count is updated here so the e2e assertion matches the
		// ground truth on disk.
		{filepath.Join(projectRoot, "samples", "transfusion.normal.jsonl"), "transfusion", 1100},
		{filepath.Join(projectRoot, "samples", "icu.normal.jsonl"), "icu", 1100},
	}
	for _, f := range files {
		dec := ingest.NewDecoder()
		res, err := dec.DecodeFile(f.path)
		if err != nil {
			t.Fatalf("decode %s: %v", f.path, err)
		}
		if len(res.BadLines) != 0 {
			t.Errorf("%s: expected 0 bad lines, got %d (first: %+v)",
				filepath.Base(f.path), len(res.BadLines), res.BadLines[0])
		}
		if len(res.Events) != f.want {
			t.Errorf("%s: want %d events, got %d",
				filepath.Base(f.path), f.want, len(res.Events))
		}
		for i, ev := range res.Events {
			if ev.Domain != f.domain {
				t.Errorf("%s event %d: domain %q (want %q)",
					filepath.Base(f.path), i, ev.Domain, f.domain)
			}
			if missing := ev.Validate(); len(missing) > 0 {
				t.Errorf("%s event %d: missing required fields: %v",
					filepath.Base(f.path), i, missing)
			}
		}
	}
}

// TestE2E_BadLinesLogged ensures that the BadLinesLog path is honoured
// when the directory is writable. We use t.TempDir() so the test is
// hermetic and parallel-safe.
func TestE2E_BadLinesLogged(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "bad_lines.log")
	dec := &ingest.Decoder{
		MaxLineBytes: 1 << 20,
		BadLinesLog:  logPath,
	}
	in := `{"domain":"transfusion","event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00","patient_placeholder":"<P-EX>","operator_id_placeholder":"<OP>","transfusion":{}}` + "\n" +
		`{not even close to json` + "\n"
	res, err := dec.DecodeStream(strings.NewReader(in))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(res.BadLines) != 1 {
		t.Errorf("want 1 bad line, got %d", len(res.BadLines))
	}
	if len(res.Events) != 1 {
		t.Errorf("want 1 good event, got %d", len(res.Events))
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Errorf("bad_lines.log not written: %v", err)
	}
}

// TestE2E_StreamAPI exercises the streaming wrapper. One malformed line
// is reported as a BadLine; the next good line still comes through.
func TestE2E_StreamAPI(t *testing.T) {
	good1 := `{"domain":"transfusion","event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00","patient_placeholder":"<P-EX>","operator_id_placeholder":"<OP>","transfusion":{}}`
	good2 := `{"domain":"icu","event_type":"sample_collected","timestamp":"2026-07-01T08:35:00+08:00","patient_placeholder":"<P-EX>","device_id_placeholder":"<DEV-002>","icu":{}}`
	in := good1 + "\n" + "{ broken\n" + good2 + "\n"
	s := ingest.NewStream(strings.NewReader(in))

	// First call returns good1.
	ev, bad, err := s.Next()
	if err != nil {
		t.Fatalf("first next: %v", err)
	}
	if bad != nil {
		t.Errorf("first next: unexpected bad line: %+v", bad)
	}
	if ev == nil || ev.Domain != "transfusion" {
		t.Errorf("first next: want transfusion event, got %+v", ev)
	}

	// Second call returns the bad line.
	ev, bad, err = s.Next()
	if err != nil {
		t.Fatalf("second next: %v", err)
	}
	if bad == nil {
		t.Errorf("second next: expected bad line, got event %+v", ev)
	}

	// Third call returns good2.
	ev, bad, err = s.Next()
	if err != nil {
		t.Fatalf("third next: %v", err)
	}
	if bad != nil {
		t.Errorf("third next: unexpected bad line: %+v", bad)
	}
	if ev == nil || ev.Domain != "icu" {
		t.Errorf("third next: want icu event, got %+v", ev)
	}

	// Fourth call: EOF.
	ev, bad, err = s.Next()
	if err != io.EOF {
		t.Errorf("fourth next: want io.EOF, got %v", err)
	}
	if ev != nil || bad != nil {
		t.Errorf("fourth next: want nil/bad, got %+v / %+v", ev, bad)
	}
}
