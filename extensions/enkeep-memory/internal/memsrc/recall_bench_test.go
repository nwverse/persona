package memsrc

import (
	"runtime"
	"testing"
	"time"
)

// maxRecallSources builds a worst-case corpus that exceeds both hard caps so the
// projection has to reject/truncate, matching the real bounded hot index.
func maxRecallSources() []RecallSource {
	var srcs []RecallSource
	for i := 0; i < 120; i++ {
		srcs = append(srcs, RecallSource{
			ID: "wf-" + itoaBench(i), Facet: "workflow", TaskType: "incident_debug",
			TaskHint:     "structured incident root cause walkthrough",
			Steps:        []string{"read only facts first", "locate the root cause", "apply minimal stopgap", "define the durable boundary"},
			AntiPatterns: []string{"mutate before measuring"},
			ActiveDays:   []string{"2026-12-10", "2026-12-12", "2026-12-15"}, Sessions: 3,
			LastDay: "2026-12-20", SourceRef: "chat/2026-12-20",
			Entities: []string{"project:alpha", "host:db-1"},
		})
	}
	for i := 0; i < 80; i++ {
		srcs = append(srcs, RecallSource{
			ID: "tp-" + itoaBench(i), Facet: "tools", ToolScope: "cli:git",
			ErrorSigs:  []string{"not_a_git_repository_or_any_parent"},
			Pitfall:    "running git from a subdirectory of a multi-repo checkout",
			Fix:        "pass -C <repo-root> explicitly instead of relying on cwd",
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2,
			LastDay: "2026-12-20", UserCorrected: i%3 == 0,
			Entities: []string{"cli:git"},
		})
	}
	return srcs
}

func itoaBench(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func BenchmarkBuildRecallIndex(b *testing.B) {
	srcs := maxRecallSources()
	opts := DefaultRecallIndexOptions()
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		idx := BuildRecallIndex(srcs, opts)
		if idx.Stats().WorkflowAdmitted == 0 {
			b.Fatal("empty index")
		}
	}
}

func BenchmarkSelectRecallRuleOnly(b *testing.B) {
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	req := RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", Query: "production incident debug root cause"}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		resp := SelectRecall(req, idx, nil, time.Now())
		if len(resp.Items) == 0 {
			b.Fatal("no items")
		}
	}
}

func BenchmarkSelectRecallToolErrorO1(b *testing.B) {
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	req := RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository_or_any_parent"}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = SelectRecall(req, idx, nil, time.Now())
	}
}

// TestRecallIndexHeapBudget verifies the bounded index retains well under the
// 200 KB hot-index heap budget. It measures the retained heap delta around a
// maximum-size build after a forced GC.
func TestRecallIndexHeapBudget(t *testing.T) {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	delta := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if delta < 0 {
		delta = 0
	}
	// The measurement includes Go runtime noise; the conservative structural
	// estimate must be < 200 KB and the real retained delta must stay bounded.
	if est := idx.Stats().EstimatedBytes; est >= 200*1024 {
		t.Fatalf("structural index estimate %d B >= 200 KB", est)
	}
	if delta > 200*1024 {
		t.Fatalf("retained heap delta %d B > 200 KB (estimate %d B)", delta, idx.Stats().EstimatedBytes)
	}
	t.Logf("workflow=%d tools=%d estimate=%d B heap_delta=%d B",
		idx.Stats().WorkflowAdmitted, idx.Stats().ToolAdmitted, idx.Stats().EstimatedBytes, delta)
}
