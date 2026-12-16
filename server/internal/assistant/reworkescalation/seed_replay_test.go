package reworkescalation

import "testing"

// Desensitized replay shape distilled from the two real 2026-12-16 Seed sessions
// (identifiers and raw text excluded; counts are aggregate). The fixture reproduces
// the observed structure: a long "one last check before starting" stretch where the
// wording paraphrases and most probes are new, but a few identical commands are
// re-run with byte-identical results. The marker must surface the same-result
// repeats as candidates while the context scorer labels the stretch as likely
// effective re-verification (a false-positive candidate for supervisor sampling).
func seedReplayMain() []StallEvent {
	ev := []StallEvent{
		NewStallEvent(EventConclusion, "调查已基本到位，再找案例并确认只读接口", "", "", false, "c1"),
		NewStallEvent(EventAction, "", "grep activity bridge", "hardcoded false argument", false, "a1"),
		NewStallEvent(EventAction, "", "sed supervise progress", "check eligibility rule", false, "a2"),
		NewStallEvent(EventConclusion, "实验证实动态帧使计数为零，先验证进展反例", "", "", false, "c2"),
		// Re-run of a read-only grep with an identical result, interleaved with new probes.
		NewStallEvent(EventAction, "", "grep domain baseline", "two matching lines", false, "a3"),
		NewStallEvent(EventAction, "", "grep domain baseline", "two matching lines", false, "a4"),
		NewStallEvent(EventAction, "", "read task leader entry", "escalate call site", false, "a5"),
		NewStallEvent(EventConclusion, "核心断点已证实，继续核查守卫基线", "", "", false, "c3"),
		NewStallEvent(EventAction, "", "go test targeted case", "pass", false, "a6"),
	}
	return ev
}

func seedReplayExtension() []StallEvent {
	return []StallEvent{
		NewStallEvent(EventAction, "", "grep manifest schema", "author schema fields", false, "b1"),
		NewStallEvent(EventAction, "", "grep manifest schema", "author schema fields", false, "b2"),
		NewStallEvent(EventAction, "", "read tool handler", "single JSON text", false, "b3"),
		NewStallEvent(EventConclusion, "接口裁决明确，动手前再核实门禁", "", "", false, "d1"),
		NewStallEvent(EventAction, "", "ls assets", "icon files present", false, "b4"),
		NewStallEvent(EventAction, "", "ls assets", "icon files present", false, "b5"),
	}
}

// contextScore classifies a marked cluster against the whole window: when other
// distinct probes and evolving conclusions surround the repeats, the cluster is a
// re-verification candidate (likely false positive); when the window is dominated by
// the same cluster with no new fingerprint, it is a stronger stall candidate. This is a
// sampling aid only; the supervisor makes the five-bucket call.
type contextScore struct {
	clusterKey        string
	repeatCount       int
	windowNewProbes   int
	windowTotalProbes int
	reverifyLikely    bool
}

func scoreClusters(events []StallEvent, marks []StallMark) []contextScore {
	distinct := map[string]bool{}
	total := 0
	for _, e := range events {
		if e.kind != EventAction {
			continue
		}
		total++
		fp := NormalizeSemantic(e.action)
		if fp == "" {
			fp = NormalizeSemantic(e.text)
		}
		distinct[fp] = true
	}
	out := make([]contextScore, 0, len(marks))
	for _, m := range marks {
		out = append(out, contextScore{
			clusterKey: m.Key(), repeatCount: m.Occurrences(),
			windowNewProbes: len(distinct), windowTotalProbes: total,
			reverifyLikely: len(distinct) > m.Occurrences(),
		})
	}
	return out
}

func TestSeedReplayMarksCandidatesAndFlagsReverify(t *testing.T) {
	for name, events := range map[string][]StallEvent{"main": seedReplayMain(), "ext": seedReplayExtension()} {
		marks := MarkStalls(events)
		var sameResult int
		for _, m := range marks {
			if m.Type() == MarkSameActionSameResult {
				sameResult++
			}
		}
		if sameResult == 0 {
			t.Fatalf("%s: expected same-result repeat candidates", name)
		}
		scores := scoreClusters(events, marks)
		if len(scores) != len(marks) {
			t.Fatalf("%s: scores=%d marks=%d", name, len(scores), len(marks))
		}
		for _, s := range scores {
			// The fixture interleaves enough distinct probes that repeats are
			// re-verification candidates, matching the real sessions' high new-fp rate.
			if !s.reverifyLikely {
				t.Fatalf("%s: cluster %q should sit among new probes", name, s.clusterKey)
			}
		}
	}
}

// A genuine tight loop (only one action fingerprint, identical result, no new
// probes) is a strong confirmed-stall candidate for sampling rather than a likely
// false positive.
func TestSeedReplayTightLoopNotReverify(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventAction, "", "status poll", "still running", false, "1"),
		NewStallEvent(EventAction, "", "status poll", "still running", false, "2"),
		NewStallEvent(EventAction, "", "status poll", "still running", false, "3"),
	}
	marks := MarkStalls(events)
	if len(marks) != 1 {
		t.Fatalf("marks=%+v", marks)
	}
	scores := scoreClusters(events, marks)
	if len(scores) != 1 || scores[0].reverifyLikely {
		t.Fatalf("tight loop must not be scored as reverification: %+v", scores)
	}
}
