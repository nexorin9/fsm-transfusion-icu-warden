package fsm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// BenchmarkCrossDomainRouter_3k runs the synthesised 3000-event
// cross-domain stream through the CrossDomainRouter. The router
// instantiates per-(encounter, domain) FSMs lazily; this benchmark
// measures the realistic "many encounters" production path.
func BenchmarkCrossDomainRouter_3k(b *testing.B) {
	root := repoRootFromBench(b)
	tRules, iRules := loadDefaultRulesPairBench(b, root)
	stream := SynthesizeLargeBenchStream(defaultBenchLargeConfig())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		router := NewCrossDomainRouter(tRules, iRules)
		for _, e := range stream {
			_, _ = router.Accept(e)
		}
		_ = router.FinalizeAll()
	}
}

// TestCrossDomainRouter_3kUnder5s is the task #22 hard wall-clock
// assertion. The router must process the 3000-event
// transfusion+ICU cross-domain stream (≥ 50 patients, 4 violation
// kinds) in ≤ 5s, matching spec.md depth-budget (c).
func TestCrossDomainRouter_3kUnder5s(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	root := repoRootFromBenchT(t)
	tRules, iRules := loadDefaultRulesPairBenchT(t, root)
	stream := SynthesizeLargeBenchStream(defaultBenchLargeConfig())
	if len(stream) < 3000 {
		t.Fatalf("synthesised stream must have ≥3000 events, got %d", len(stream))
	}

	// Sanity-check the stream composition (depth budget verification).
	summary := SummariseBenchStream(stream)
	if summary.DistinctPatients < 50 {
		t.Errorf("expected ≥ 50 distinct patients, got %d", summary.DistinctPatients)
	}
	if summary.TransfusionEvents == 0 || summary.ICUEvents == 0 {
		t.Errorf("stream should span both domains: t=%d icu=%d",
			summary.TransfusionEvents, summary.ICUEvents)
	}

	// Also write the summary to disk so the bench_results.json
	// collection step (task #22) can re-use it without re-running
	// the synthesiser.
	brief := briefSummary{
		TotalEvents:       summary.TotalEvents,
		DistinctPatients:  summary.DistinctPatients,
		TransfusionEvents: summary.TransfusionEvents,
		ICUEvents:         summary.ICUEvents,
		EncounterCount:    summary.EncounterCount,
		NormalEvents:      summary.NormalEvents,
		ViolationsByKind:  summary.ViolationsByKind,
	}
	if err := writeBenchArtifact(root, "stream_summary.json", brief); err != nil {
		t.Logf("write stream_summary.json: %v (non-fatal)", err)
	}

	start := time.Now()
	router := NewCrossDomainRouter(tRules, iRules)
	for _, e := range stream {
		_, _ = router.Accept(e)
	}
	_ = router.FinalizeAll()
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Errorf("cross-domain 3000 events took %v, want ≤ 5s", elapsed)
	}
	stats := router.Stats()
	t.Logf("cross-domain: %d events in %v (%.2f µs/event); encounters=%d t=%d icu=%d unknown=%d",
		len(stream), elapsed,
		float64(elapsed.Microseconds())/float64(len(stream)),
		stats.EncounterCount, stats.TransfusionEvents, stats.ICUEvents, stats.UnknownEvents)
}

// TestCrossDomainRouter_LargeBenchSnapshot runs the same 3000-event
// stream but snapshots the final router topology so the benchmark
// runner (benchmark/bench_results.json) can record both the wall
// clock and the per-(encounter, domain) violation breakdown.
func TestCrossDomainRouter_LargeBenchSnapshot(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	root := repoRootFromBenchT(t)
	tRules, iRules := loadDefaultRulesPairBenchT(t, root)
	stream := SynthesizeLargeBenchStream(defaultBenchLargeConfig())

	router := NewCrossDomainRouter(tRules, iRules)
	for _, e := range stream {
		_, _ = router.Accept(e)
	}
	allViolations := router.FinalizeAll()
	stats := router.Stats()

	// Build a JSON-serialisable report. Counts are computed once
	// (test only) so the JSON file doesn't bloat.
	kindCounts := map[string]int{}
	severityCounts := map[int]int{}
	domainCounts := map[string]int{}
	for _, v := range allViolations {
		kindCounts[string(v.Kind)]++
		severityCounts[v.Severity]++
		domainCounts[v.Domain]++
	}
	report := struct {
		Events         int            `json:"events"`
		Encounters     int            `json:"encounters"`
		TransfusionEv  int            `json:"transfusion_events"`
		ICUEv          int            `json:"icu_events"`
		UnknownEv      int            `json:"unknown_events"`
		Violations     int            `json:"violations"`
		KindCounts     map[string]int `json:"kind_counts"`
		SeverityCounts map[int]int    `json:"severity_counts"`
		DomainCounts   map[string]int `json:"domain_counts"`
	}{
		Events:         len(stream),
		Encounters:     stats.EncounterCount,
		TransfusionEv:  stats.TransfusionEvents,
		ICUEv:          stats.ICUEvents,
		UnknownEv:      stats.UnknownEvents,
		Violations:     len(allViolations),
		KindCounts:     kindCounts,
		SeverityCounts: severityCounts,
		DomainCounts:   domainCounts,
	}
	path := filepath.Join(root, "benchmark", "cross_domain_3k_violation_summary.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	buf, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("snapshot written: %s (events=%d, violations=%d)",
		path, report.Events, report.Violations)
}

// --- helpers --------------------------------------------------------------

// briefSummary is a minimal summary written to disk so the bench
// report can be assembled without re-running the synthesiser.
type briefSummary struct {
	TotalEvents       int            `json:"total_events"`
	DistinctPatients  int            `json:"distinct_patients"`
	TransfusionEvents int            `json:"transfusion_events"`
	ICUEvents         int            `json:"icu_events"`
	EncounterCount    int            `json:"encounter_count"`
	NormalEvents      int            `json:"normal_events"`
	ViolationsByKind  map[string]int `json:"violations_by_kind"`
}

func repoRootFromBench(b *testing.B) string {
	b.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		b.Fatalf("abs: %v", err)
	}
	return root
}

func repoRootFromBenchT(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for d := cwd; ; d = filepath.Dir(d) {
		sentinel := filepath.Join(d, "rules", "transfusion.default.json")
		if _, err := os.Stat(sentinel); err == nil {
			return d
		}
		if d == "/" || d == filepath.Dir(d) {
			t.Fatalf("could not locate project root from %s", cwd)
			return ""
		}
	}
}

func loadDefaultRulesPairBench(b *testing.B, root string) (*Rules, *Rules) {
	b.Helper()
	tRules, err := LoadRules(filepath.Join(root, "rules/transfusion.default.json"))
	if err != nil {
		b.Fatalf("load transfusion.default.json: %v", err)
	}
	iRules, err := LoadRules(filepath.Join(root, "rules/icu.default.json"))
	if err != nil {
		b.Fatalf("load icu.default.json: %v", err)
	}
	return tRules, iRules
}

func loadDefaultRulesPairBenchT(t *testing.T, root string) (*Rules, *Rules) {
	t.Helper()
	tRules, err := LoadRules(filepath.Join(root, "rules/transfusion.default.json"))
	if err != nil {
		t.Fatalf("load transfusion.default.json: %v", err)
	}
	iRules, err := LoadRules(filepath.Join(root, "rules/icu.default.json"))
	if err != nil {
		t.Fatalf("load icu.default.json: %v", err)
	}
	return tRules, iRules
}

func writeBenchArtifact(root, name string, payload any) error {
	// 1. prefer the project-root benchmark/ directory
	candidates := []string{
		filepath.Join(root, "benchmark", name),
		filepath.Join(root, "dist", name),
	}
	for _, p := range candidates {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			continue
		}
		buf, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(p, buf, 0o644)
	}
	return nil
}
