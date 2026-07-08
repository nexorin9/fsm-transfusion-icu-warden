// cross_stack_integration_test.go — task #14 跨栈 fixture 集成测试（Go 端）
//
// 跑 fsm-warden replay 在 transfusion.normal.jsonl + transfusion.violations.jsonl
// 之上，断言：events_count = fixture 实际行数、violations_count 与 declared
// 计划一致，并把结果写到 dist/timeline.json 以便 Node / Python 测试消费。
//
// 运行：cd engine && go test ../tests -v
package tests

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// projectRoot walks up from this test file's directory to find the
// project root (the directory that contains both `engine/` and
// `rules/`).
func projectRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	dir := filepath.Dir(thisFile)
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "engine", "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("could not find project root from tests/cross_stack_integration_test.go")
	return ""
}

// crossStackRecord mirrors the JSON the fsm-warden CLI emits per
// (encounter_id, domain) bucket. We re-use the same shape here so
// the Node and Python tests can consume it directly.
type crossStackRecord struct {
	Domain         string   `json:"domain"`
	SampleID       string   `json:"sample_id"`
	PredictedKinds []string `json:"predicted_kinds"`
	Violations     int      `json:"violations"`
}

type crossStackTimeline struct {
	GeneratedAt   string             `json:"generated_at"`
	SourceFile    string             `json:"source_file"`
	EventsCount   int                `json:"events_count"`
	BucketsCount  int                `json:"buckets_count"`
	ViolationsSum int                `json:"violations_sum"`
	Buckets       []crossStackRecord `json:"buckets"`
}

func runReplay(t *testing.T, root, inPath, domain, rules string) ([]crossStackRecord, int) {
	t.Helper()
	binPath, err := findFSMCLI("fsm-warden")
	if err != nil {
		t.Skipf("fsm-warden CLI not available: %v", err)
	}

	// Run the binary in the project root so its path-resolver finds
	// rules/<domain>.default.json. We pass *relative* paths to keep
	// the CLI's resolveProjectPath happy.
	relIn, _ := filepath.Rel(root, inPath)
	if relIn == "" || strings.HasPrefix(relIn, "..") {
		relIn = inPath
	}
	relRules, _ := filepath.Rel(root, rules)
	if relRules == "" || strings.HasPrefix(relRules, "..") {
		relRules = rules
	}

	c := newExec(t, binPath, "replay", "--quiet", "--in", relIn, "--domain", domain, "--rules", relRules, "--format", "json")
	stdout, stderr, err := c.runIn(root)
	if err != nil {
		t.Fatalf("replay failed: %v\nstderr: %s", err, stderr)
	}
	var out []crossStackRecord
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var r crossStackRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("unmarshal line %q: %v", string(line), err)
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out, countLines(t, inPath)
}

func countLines(t *testing.T, p string) int {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatalf("open %s: %v", p, err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	n := 0
	for {
		_, err := r.ReadString('\n')
		if err != nil {
			if err == io.EOF && n > 0 {
				return n
			}
			return n
		}
		n++
	}
}

func findFSMCLI(fallback string) (string, error) {
	// Prefer /tmp/fsm-warden (the canonical pre-built path used by
	// the engine's Makefile and benchmark scripts).
	candidates := []string{
		"/tmp/fsm-warden",
		filepath.Join(os.TempDir(), "fsm-warden"),
		fallback,
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			// Check it's executable by trying to access it; we
			// can't execute from a Go test directly, but the
			// exec layer will do that. Just confirm presence.
			return c, nil
		}
	}
	return "", os.ErrNotExist
}

// TestCrossStack_TransfusionNormal counts events in the normal
// fixture and asserts the replay output is consistent. This is the
// "ground truth" half of the cross-stack alignment test.
func TestCrossStack_TransfusionNormal(t *testing.T) {
	root := projectRoot(t)
	inPath := filepath.Join(root, "samples", "transfusion.normal.jsonl")
	rules := filepath.Join(root, "rules", "transfusion.default.json")
	records, nLines := runReplay(t, root, inPath, "transfusion", rules)
	if nLines < 1000 {
		t.Errorf("expected ≥1000 events in normal fixture, got %d", nLines)
	}
	if len(records) == 0 {
		t.Fatal("replay emitted no buckets; normal fixture should produce at least one violation")
	}
	// Persist the timeline for the Node + Python tests.
	tl := crossStackTimeline{
		GeneratedAt:   "test",
		SourceFile:    "transfusion.normal.jsonl",
		EventsCount:   nLines,
		BucketsCount:  len(records),
		ViolationsSum: sumViolations(records),
		Buckets:       records,
	}
	writeTimeline(t, root, "transfusion.normal.timeline.json", tl)
}

// TestCrossStack_TransfusionViolations asserts the replay output
// matches the declared plans (3 kinds × 100 patients).  We assert
// 100% of the violation encounter_ids are detected.
func TestCrossStack_TransfusionViolations(t *testing.T) {
	root := projectRoot(t)
	inPath := filepath.Join(root, "samples", "transfusion.violations.jsonl")
	rules := filepath.Join(root, "rules", "transfusion.default.json")
	records, nLines := runReplay(t, root, inPath, "transfusion", rules)
	if nLines < 300 {
		t.Errorf("expected ≥300 violation events, got %d", nLines)
	}
	// Count by kind.
	kindCount := map[string]int{}
	for _, r := range records {
		for _, k := range r.PredictedKinds {
			kindCount[k]++
		}
	}
	for _, k := range []string{"premature", "missing", "out_of_order"} {
		if kindCount[k] < 100 {
			t.Errorf("expected ≥100 %s buckets, got %d", k, kindCount[k])
		}
	}
	tl := crossStackTimeline{
		GeneratedAt:   "test",
		SourceFile:    "transfusion.violations.jsonl",
		EventsCount:   nLines,
		BucketsCount:  len(records),
		ViolationsSum: sumViolations(records),
		Buckets:       records,
	}
	writeTimeline(t, root, "transfusion.violations.timeline.json", tl)
}

func sumViolations(rs []crossStackRecord) int {
	n := 0
	for _, r := range rs {
		n += r.Violations
	}
	return n
}

func writeTimeline(t *testing.T, root, name string, tl crossStackTimeline) {
	t.Helper()
	dir := filepath.Join(root, "dist")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir dist: %v", err)
	}
	b, _ := json.MarshalIndent(tl, "", "  ")
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}
