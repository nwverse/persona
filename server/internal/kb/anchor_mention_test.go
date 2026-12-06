package kb

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

// runTwoClassAnchor reads msgs backwards in fixed-size pages (each page oldest first), resuming the filter from its
// JSON state after every page when resume is set, and returns the emitted non-omission positions plus the near-class
// membership the filter reported.
func runTwoClassAnchor(t *testing.T, msgs []SourceMessage, mineSpan, mentionSpan, chunk int, resume bool) (kept []int, nearMine, nearMention map[int]bool) {
	t.Helper()
	nearMine = map[int]bool{}
	nearMention = map[int]bool{}
	f := NewAnchorFilter(mine, mineSpan, nil)
	f.MentionAnchor = func(m SourceMessage) bool { return m.Mentioned }
	f.MentionSpan = mentionSpan
	f.NearMine = func(m SourceMessage) {
		var p int
		fmt.Sscan(m.Position, &p)
		nearMine[p] = true
	}
	f.NearMention = func(m SourceMessage) {
		var p int
		fmt.Sscan(m.Position, &p)
		nearMention[p] = true
	}
	var out []SourceMessage
	for end := len(msgs); end > 0; {
		start := max(0, end-chunk)
		out = append(out, f.Push(msgs[start:end])...)
		end = start
		if resume {
			raw, err := json.Marshal(f.State())
			if err != nil {
				t.Fatal(err)
			}
			var st AnchorFilterState
			if err := json.Unmarshal(raw, &st); err != nil {
				t.Fatal(err)
			}
			f = NewAnchorFilter(mine, mineSpan, &st)
			f.MentionAnchor = func(m SourceMessage) bool { return m.Mentioned }
			f.MentionSpan = mentionSpan
			f.NearMine = func(m SourceMessage) {
				var p int
				fmt.Sscan(m.Position, &p)
				nearMine[p] = true
			}
			f.NearMention = func(m SourceMessage) {
				var p int
				fmt.Sscan(m.Position, &p)
				nearMention[p] = true
			}
		}
	}
	out = append(out, f.Flush()...)
	for _, m := range out {
		if m.Type == TypeOmitted {
			continue
		}
		var p int
		fmt.Sscan(m.Position, &p)
		kept = append(kept, p)
	}
	slices.Sort(kept)
	return kept, nearMine, nearMention
}

// expectedTwoClassWindows is the union of ±span windows around mine and mention anchors.
func expectedTwoClassWindows(msgs []SourceMessage, mineSpan, mentionSpan int) []int {
	keep := map[int]bool{}
	for i, m := range msgs {
		switch {
		case m.Mine:
			for j := max(0, i-mineSpan); j <= min(len(msgs)-1, i+mineSpan); j++ {
				keep[j] = true
			}
		case m.Mentioned:
			for j := max(0, i-mentionSpan); j <= min(len(msgs)-1, i+mentionSpan); j++ {
				keep[j] = true
			}
		}
	}
	var out []int
	for p := range keep {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func TestAnchorFilterTwoClassesOwnSpans(t *testing.T) {
	const n = 400
	msgs := conversation(n, 60, 300) // owner anchors
	for _, p := range []int{120, 250} {
		msgs[p].Mentioned = true // mention-only anchors with their own windows
	}
	// The two classes' anchors are disjoint here so the expected windows are the exact union.
	want := expectedTwoClassWindows(msgs, 5, 7)
	for _, resume := range []bool{false, true} {
		got, nearMine, nearMention := runTwoClassAnchor(t, msgs, 5, 7, 13, resume)
		if !slices.Equal(got, want) {
			t.Fatalf("resume=%v kept %v, want %v", resume, got, want)
		}
		// Every kept position inside a mine window is reported near-mine; every one inside a mention window near-mention.
		for _, p := range got {
			inMine := false
			for _, a := range []int{60, 300} {
				if p >= a-5 && p <= a+5 {
					inMine = true
				}
			}
			inMention := false
			for _, a := range []int{120, 250} {
				if p >= a-7 && p <= a+7 {
					inMention = true
				}
			}
			if inMine && !nearMine[p] {
				t.Fatalf("resume=%v position %d in a mine window but not reported NearMine", resume, p)
			}
			if inMention && !nearMention[p] {
				t.Fatalf("resume=%v position %d in a mention window but not reported NearMention", resume, p)
			}
			if !inMine && nearMine[p] {
				t.Fatalf("resume=%v position %d reported NearMine outside every mine window", resume, p)
			}
			if !inMention && nearMention[p] {
				t.Fatalf("resume=%v position %d reported NearMention outside every mention window", resume, p)
			}
		}
		// The mention-only anchors themselves are reported to the mention class.
		for _, p := range []int{120, 250} {
			if !nearMention[p] {
				t.Fatalf("resume=%v mention anchor %d not reported NearMention", resume, p)
			}
		}
	}
}

// A message matching both anchor predicates opens the owner (mine) class: its own sender fact decides it, and the
// mine span applies.
func TestAnchorFilterClassPrecedenceMine(t *testing.T) {
	f := NewAnchorFilter(mine, 5, nil)
	f.MentionAnchor = func(m SourceMessage) bool { return m.Mentioned }
	m := SourceMessage{Mine: true, Mentioned: true}
	isAnchor, mineClass, width := f.anchorClass(m)
	if !isAnchor || !mineClass || width != 5 {
		t.Fatalf("dual anchor classified as anchor=%v mine=%v width=%d, want mine class width 5", isAnchor, mineClass, width)
	}
}

// When the two spans differ and windows do not overlap, the smaller class's window is not widened by the ring cap:
// a mention anchor with span 1 keeps only its own three positions even though the mine class buffers 5.
func TestAnchorFilterMentionSpanIsNotWidenedByMineRing(t *testing.T) {
	const n = 200
	msgs := conversation(n, 100) // one mine anchor, span 5
	msgs[40].Mentioned = true    // isolated mention anchor, span 1: window [39,41]
	want := append(expectedTwoClassWindows(msgs, 5, 1))
	got, _, nearMention := runTwoClassAnchor(t, msgs, 5, 1, 7, false)
	if !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
	for _, p := range []int{39, 40, 41} {
		if !nearMention[p] {
			t.Fatalf("mention window edge %d not near-mention: %v", p, nearMention)
		}
	}
	for _, p := range []int{38, 42} {
		if nearMention[p] {
			t.Fatalf("position %d outside the mention span was marked near-mention", p)
		}
	}
}

// A persisted filter state from the old single-class shape (no older_mention field) restores as the mine class, so
// an Older window crossing a restart keeps reporting NearMine.
func TestAnchorFilterStateDefaultsToMineClass(t *testing.T) {
	st := AnchorFilterState{Older: 2}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var restored AnchorFilterState
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.OlderMention {
		t.Fatal("missing older_mention must restore as false (mine class)")
	}
	f := NewAnchorFilter(mine, 5, &restored)
	var got []int
	f.NearMine = func(m SourceMessage) { got = append(got, mustPos(m)) }
	f.NearMention = func(m SourceMessage) { t.Fatalf("NearMention called from a legacy mine window: %+v", m) }
	// A page is oldest first; the filter scans it newest to oldest. The persisted Older=2 window belongs to the mine
	// class, so both messages are reported NearMine in scan order (newest first).
	base := time.Date(2025, 3, 1, 8, 0, 0, 0, time.UTC)
	out := f.Push([]SourceMessage{
		{ID: "9", Position: "9", At: base.Add(9 * time.Minute)},
		{ID: "10", Position: "10", At: base.Add(10 * time.Minute)},
	})
	if len(out) != 2 {
		t.Fatalf("expected the two Older messages emitted, got %d", len(out))
	}
	if !slices.Equal(got, []int{10, 9}) {
		t.Fatalf("near-mine reports %v, want [10 9]", got)
	}
}

func mustPos(m SourceMessage) int {
	var p int
	fmt.Sscan(m.Position, &p)
	return p
}
