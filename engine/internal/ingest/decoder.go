// Package ingest — JSONL streaming decoder with per-line error isolation.
//
// A single bad row must not stop the stream. This is the clinical reality:
// real HIS exports contain occasional malformed lines (truncated rows,
// mid-write crashes, vendor field drift). Stopping the FSM at row 27 of
// 3000 defeats the audit use case.
package ingest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync/atomic"
)

// DecodeResult is what callers iterate over: a stream of successful events
// alongside a list of bad rows with line numbers. The bad rows are kept
// (not discarded) so the evidence pack can later show "we saw N malformed
// rows, here is where" — auditors love this.
type DecodeResult struct {
	Events    []Event
	BadLines  []BadLine
	LineCount int
}

// BadLine records one parsing failure with enough context to locate it in
// the source file and to seed an evidence-pack "anomaly" entry.
type BadLine struct {
	LineNumber int    `json:"line_number"`
	Raw        string `json:"raw"`
	Err        string `json:"err"`
}

// Decoder reads JSONL from an io.Reader and emits *Event values. It is
// stateless across lines — adapter normalisation is the caller's job.
type Decoder struct {
	// MaxLineBytes caps the memory a single line can consume. A 1 MiB cap
	// is generous for clinical events (~1 KiB) but defends against the
	// pathological "a binary blob leaked into the JSONL" case.
	MaxLineBytes int
	// BadLinesLog is the optional path to a *append-only* log file. When
	// set, every BadLine is also written here. The path is opened with
	// O_APPEND so existing entries are preserved.
	BadLinesLog string
}

// NewDecoder returns a Decoder with sensible defaults.
func NewDecoder() *Decoder {
	return &Decoder{MaxLineBytes: 1 << 20} // 1 MiB
}

// DecodeStream reads JSONL from r and returns a DecodeResult. The reader
// is consumed to EOF. Caller should switch the reader to the desired
// adapter normalisation *before* calling this — the decoder itself
// does not invoke adapters.
func (d *Decoder) DecodeStream(r io.Reader) (*DecodeResult, error) {
	res := &DecodeResult{}
	scanner := bufio.NewScanner(r)
	if d.MaxLineBytes > 0 {
		scanner.Buffer(make([]byte, 0, 64*1024), d.MaxLineBytes)
	}
	var badSink io.Writer
	if d.BadLinesLog != "" {
		f, err := os.OpenFile(d.BadLinesLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			badSink = f
			defer f.Close()
		}
		// If we cannot open the log, we *continue* and just skip the
		// persistence. The in-memory BadLines slice is still populated.
	}
	for scanner.Scan() {
		res.LineCount++
		line := scanner.Bytes()
		// Skip empty / whitespace-only lines silently. Real exports often
		// have a trailing newline we don't want to count as a bad row.
		if len(trimSpace(line)) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			bl := BadLine{
				LineNumber: res.LineCount,
				Raw:        string(line),
				Err:        err.Error(),
			}
			res.BadLines = append(res.BadLines, bl)
			if badSink != nil {
				// Best-effort write; do not block the stream on it.
				_, _ = fmt.Fprintf(badSink, "line=%d err=%q raw=%q\n",
					bl.LineNumber, bl.Err, bl.Raw)
			}
			continue
		}
		res.Events = append(res.Events, ev)
	}
	if err := scanner.Err(); err != nil {
		return res, fmt.Errorf("scan: %w", err)
	}
	return res, nil
}

// DecodeFile is a thin convenience wrapper.
func (d *Decoder) DecodeFile(path string) (*DecodeResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return d.DecodeStream(f)
}

// trimSpace is a zero-alloc bytes-trim used only to decide if a line
// is empty. We avoid strings.TrimSpace because it allocates.
func trimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && isSpace(b[start]) {
		start++
	}
	for end > start && isSpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// Stream is a streaming wrapper for callers that do not want to buffer
// the whole result in memory (e.g. a 1 GiB daily export). It is *not* the
// default DecodeStream path because most clinical exports are < 100 MiB
// and buffering lets the caller sort/iterate twice. But for the truly
// large case, Stream pushes one event at a time.
type Stream struct {
	dec    *Decoder
	sc     *bufio.Scanner
	closed atomic.Bool
}

// NewStream wraps r in a streaming JSONL reader.
func NewStream(r io.Reader) *Stream {
	s := &Stream{}
	s.dec = NewDecoder()
	s.sc = bufio.NewScanner(r)
	s.sc.Buffer(make([]byte, 0, 64*1024), s.dec.MaxLineBytes)
	return s
}

// Next returns the next event, or (nil BadLine, io.EOF) at end of stream.
// On a malformed line, it returns the BadLine and a nil Event; the caller
// decides whether to abort or continue. (DecodeStream is the "continue"
// version; Stream is the "decide" version.)
func (s *Stream) Next() (event *Event, bad *BadLine, err error) {
	if s.closed.Load() {
		return nil, nil, io.EOF
	}
	for s.sc.Scan() {
		line := s.sc.Bytes()
		if len(trimSpace(line)) == 0 {
			continue
		}
		var ev Event
		if jerr := json.Unmarshal(line, &ev); jerr != nil {
			return nil, &BadLine{
				LineNumber: 0, // we don't track per-stream line numbers
				Raw:        string(line),
				Err:        jerr.Error(),
			}, nil
		}
		return &ev, nil, nil
	}
	if serr := s.sc.Err(); serr != nil {
		return nil, nil, serr
	}
	s.closed.Store(true)
	return nil, nil, io.EOF
}
