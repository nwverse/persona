package transcript

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func itemIDs(items []proto.Item) (ids []string) {
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

// The records that do not end the turn they stand in go, the rest stay as they were, and the page given is not changed.
func TestTurnEndsOfAnotherTurnAreLeftOut(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	text := func(id, role string, sec int) proto.Item {
		return proto.Item{ID: id, Role: role, Kind: proto.KindText, Text: "x", TS: at.Add(time.Duration(sec) * time.Second)}
	}
	end := func(id, input string, sec int) proto.Item {
		return proto.Item{ID: id, Role: "system", Kind: "turn_duration", TS: at.Add(time.Duration(sec) * time.Second), TurnDuration: &proto.TurnDuration{UserItemID: input}}
	}
	page := []proto.Item{end("d0", "u0", 0), text("u1", "user", 1), text("a1", "assistant", 2), end("d1", "u1", 3), text("u2", "user", 4), text("a2", "assistant", 5), end("late", "u1", 6), end("unnamed", "", 7), end("d2", "u2", 8)}
	before := itemIDs(page)

	if got, want := itemIDs(WithoutEarlierTurnEnds(page)), []string{"d0", "u1", "a1", "d1", "u2", "a2", "unnamed", "d2"}; !slices.Equal(got, want) {
		t.Errorf("WithoutEarlierTurnEnds = %v, want %v", got, want)
	}
	finished := at.Add(7 * time.Second)
	for _, tc := range []struct {
		name       string
		compaction *proto.Compaction
		want       []string
	}{
		{"none", nil, before},
		{"finished", &proto.Compaction{State: proto.CompactionDone, StartedAt: at.Add(6 * time.Second), FinishedAt: &finished}, []string{"d0", "u1", "a1", "d1", "u2", "a2", "d2"}},
		{"running", &proto.Compaction{State: proto.CompactionRunning, StartedAt: at.Add(6 * time.Second)}, []string{"d0", "u1", "a1", "d1", "u2", "a2"}},
		{"running since nobody knows when", &proto.Compaction{State: proto.CompactionRunning}, []string{"u1", "a1", "u2", "a2"}},
	} {
		if got := itemIDs(WithoutCompactionEnds(proto.Session{Compaction: tc.compaction}, page)); !slices.Equal(got, tc.want) {
			t.Errorf("WithoutCompactionEnds with a compaction %s = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !slices.Equal(itemIDs(page), before) {
		t.Errorf("the page itself changed: %v", itemIDs(page))
	}
}

// An end inside the compaction's interval stays only when its runtime names the input of the turn it stands in, and a
// compaction of that runtime never does.
func TestCompactionKeepsEndsThatNameTheirInput(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	const agy, codex, claude = "agy_turn_end", "codex_task_complete", "claude_turn_duration"
	user := func(id string) proto.Item { return proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: "x"} }
	joined := user("joined")
	joined.Queued = true
	work := proto.Item{ID: "w", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "w"}
	asked := proto.Item{ID: "asked", Role: "system", Kind: proto.KindNotice, Text: CompactNotice}
	compacted := proto.Item{ID: "compacted", Role: "system", Kind: proto.KindNotice, Text: CompactedNotice}
	end := func(source, input string) proto.Item {
		return proto.Item{ID: "end", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{Source: source, UserItemID: input, ParentUUID: "w", TurnID: "t"}}
	}
	for _, tc := range []struct {
		name string
		page []proto.Item
		kept bool
	}{
		{"agy, own input", []proto.Item{user("u"), work, end(agy, "u")}, true},
		{"agy, input that joined", []proto.Item{user("u"), work, joined, work, end(agy, "joined")}, true},
		{"agy, input sent while it compacts", []proto.Item{user("u"), work, end(agy, "u"), asked, user("u2"), compacted, work, end(agy, "u2")}, true},
		{"agy, compaction's own", []proto.Item{user("u"), work, asked, compacted, end(agy, "")}, false},
		{"agy, compaction without its command", []proto.Item{user("u"), work, compacted, end(agy, "u")}, false},
		{"agy, two compactions, one command", []proto.Item{user("u"), work, asked, compacted, compacted, end(agy, "u")}, false},
		{"agy, late end of an earlier turn", []proto.Item{user("u"), work, user("u2"), work, end(agy, "u")}, false},
		{"agy, input not on the page", []proto.Item{work, end(agy, "u")}, false},
		{"codex, own input", []proto.Item{user("u"), work, end(codex, "u")}, true},
		{"codex, compacted on the way", []proto.Item{user("u"), work, compacted, work, end(codex, "u")}, true},
		{"codex, compaction's own", []proto.Item{user("u"), work, compacted, end(codex, "")}, false},
		{"claude", []proto.Item{user("u"), work, end(claude, "")}, false},
		{"unknown runtime", []proto.Item{user("u"), work, end("", "u")}, false},
		{"no details", []proto.Item{user("u"), work, {ID: "end", Kind: "turn_duration"}}, false},
	} {
		finished := at.Add(time.Second)
		for state, c := range map[string]*proto.Compaction{
			"done":                  {State: proto.CompactionDone, StartedAt: at, FinishedAt: &finished},
			"running":               {State: proto.CompactionRunning, StartedAt: at},
			"running, no one knows": {State: proto.CompactionRunning},
		} {
			for _, ts := range []time.Time{at, finished} {
				page := slices.Clone(tc.page)
				for i := range page {
					page[i].TS = ts
				}
				got := WithoutCompactionEnds(proto.Session{Compaction: c}, page)
				if kept := len(got) > 0 && got[len(got)-1].ID == "end"; kept != tc.kept {
					t.Errorf("%s, %s at %v: end kept = %v, want %v", tc.name, state, ts.Sub(at), kept, tc.kept)
				}
			}
		}
	}
}
