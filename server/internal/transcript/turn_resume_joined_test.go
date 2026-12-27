package transcript

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A message that joined a turn can be recorded behind the error that ended the turn (#41397).
func TestAssessTurnResumeTiesAJoinedMessageToTheErrorBeforeIt(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 1, 5, 10, min, 0, 0, time.UTC) }
	const failure = "stream error: stream ID 431; INTERNAL_ERROR; received from peer"
	opening := proto.Item{Role: "user", Kind: proto.KindText, Text: "check the build", ClientMsgID: "first", TS: at(1)}
	work := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Looking.", TS: at(2)}
	broken := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "API Error: " + failure, TS: at(30)}
	joined := proto.Item{Role: "user", Kind: proto.KindText, Text: "and the tests", ClientMsgID: "joined", Queued: true, TS: at(10)}
	with := func(it proto.Item, change func(*proto.Item)) proto.Item { change(&it); return it }
	for _, tc := range []struct {
		name   string
		items  []proto.Item
		failed bool
	}{
		{name: "behind the error", items: []proto.Item{opening, work, broken, joined}, failed: true},
		{name: "behind the error and another joined message", failed: true, items: []proto.Item{opening, work, broken,
			with(joined, func(it *proto.Item) { it.ClientMsgID, it.TS = "earlier", at(5) }), joined}},
		{name: "a notice of the runtime, then the end mark", failed: true, items: []proto.Item{opening, work,
			with(broken, func(it *proto.Item) { it.Role, it.Kind, it.IsError = "system", proto.KindNotice, true }), {Kind: "turn_duration", TS: at(30)}, joined}},
		{name: "another turn between the error and the message", items: []proto.Item{opening, work, broken,
			with(opening, func(it *proto.Item) { it.ClientMsgID, it.TS = "second", at(30) }), joined}},
		{name: "a turn of its own after the error", items: []proto.Item{opening, work, broken,
			with(joined, func(it *proto.Item) { it.Queued = false })}},
		{name: "sent after the error", items: []proto.Item{opening, work, broken, with(joined, func(it *proto.Item) { it.TS = at(31) })}},
		{name: "no times", items: []proto.Item{opening, work, with(broken, func(it *proto.Item) { it.TS = time.Time{} }),
			with(joined, func(it *proto.Item) { it.TS = time.Time{} })}},
		{name: "the turn went on after an error", items: []proto.Item{opening, broken, with(work, func(it *proto.Item) { it.TS = at(31) }), joined}},
		{name: "work after the message", items: []proto.Item{opening, work, broken, joined,
			{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read", TS: at(32)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.items {
				tc.items[i].Seq, tc.items[i].ID = i+1, string(rune('a'+i))
			}
			b, reason := AssessTurnResume(tc.items, false, "joined")
			if reason != TurnResumeEligible || b.FailedBefore() != tc.failed || b.MatchesOwnerFailure(failure) != tc.failed {
				t.Errorf("reason = %q, failed before = %v, matches the turn's error = %v, want %v", reason, b.FailedBefore(), b.MatchesOwnerFailure(failure), tc.failed)
			}
		})
	}
}

// Whatever surrounds it, a joined message counts as failed only with an error that is no older than it as the last thing
// done before it, and nothing done after it.
func TestAssessTurnResumeFailedBeforeProperties(t *testing.T) {
	kinds := map[string]proto.Item{
		"text":  {Role: "assistant", Kind: proto.KindText, Text: "Looking."},
		"error": {Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 upstream unavailable"},
		"tool":  {Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read"},
		"user":  {Role: "user", Kind: proto.KindText, Text: "one more thing", Queued: true},
		"open":  {Role: "user", Kind: proto.KindText, Text: "another turn"},
		"done":  {Role: "user", Kind: proto.KindToolResult, ToolUseID: "t0", Text: "ok"},
		"end":   {Kind: "turn_duration"},
	}
	names := []string{"text", "error", "tool", "done", "user", "open", "end"}
	rapid.Check(t, func(t *rapid.T) {
		start, sent := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC), rapid.IntRange(0, 20).Draw(t, "sent")
		var items []proto.Item
		add := func(it proto.Item, minute int) {
			it.Seq, it.ID, it.TS = len(items)+1, "i"+strings.Repeat("x", len(items)), start.Add(time.Duration(minute)*time.Minute)
			if it.Kind == proto.KindToolUse {
				it.ToolUseID = it.ID
			}
			items = append(items, it)
		}
		want, later := false, false
		for _, name := range rapid.SliceOfN(rapid.SampledFrom(names), 0, 6).Draw(t, "before") {
			minute := rapid.IntRange(0, 20).Draw(t, "minute")
			add(kinds[name], minute)
			if name != "user" && name != "end" {
				want = name == "error" && minute >= sent
			}
		}
		add(proto.Item{Role: "user", Kind: proto.KindText, Text: "and the tests", ClientMsgID: "joined", Queued: true}, sent)
		for _, name := range rapid.SliceOfN(rapid.SampledFrom(names), 0, 3).Draw(t, "after") {
			add(kinds[name], 21)
			later = later || name == "user" || name == "open" // what another input brings is not the owner's turn
			want = want && (later || name == "end")
		}
		if b, reason := AssessTurnResume(items, false, "joined"); reason == TurnResumeEligible && b.FailedBefore() != want {
			t.Fatalf("failed before = %v, want %v", b.FailedBefore(), want)
		}
	})
}

// A session's error is the owner's when it says the same, also as the preview a row can carry: one line, cut when long.
func TestMatchesOwnerFailureReadsPreviews(t *testing.T) {
	long := "529 overloaded:\n" + strings.Repeat("the service is busy ", 20)
	preview := func(s string, n int) string { return string([]rune(strings.Join(strings.Fields(s), " "))[:n]) + "…" }
	for _, tc := range []struct {
		name, own, said string
		want            bool
	}{
		{"the same", "503 upstream", "503 upstream", true},
		{"with the prefix of the transcript", "503 upstream", "API Error: 503 upstream", true},
		{"on one line", "503\n  upstream", "503 upstream", true},
		{"a long one, cut", long, "API Error: " + preview(long, 189), true},
		{"cut in the transcript", preview(long, 300), long, true},
		{"cut on both sides", preview(long, 300), preview(long, 189), true},
		{"another long one that differs in the preview", strings.Replace(long, "busy the", "down the", 1), preview(long, 189), false},
		{"another long one that differs behind the preview", long + "again", preview(long, 189), true},
		{"just enough to tell", long, preview(long, 100), true},
		{"cut too short to tell", long, preview(long, 99), false},
		{"longer than the error itself", "503 upstream", preview(long, 189), false},
		{"another one", "503 upstream", "401 unauthorized", false},
		{"no error in the transcript", "", "", false},
		{"no error in the session", "503 upstream", "", false},
		{"only an ellipsis", "503 upstream", "…", false},
	} {
		if got := (TurnResumeBoundary{ownerFailure: tc.own}).MatchesOwnerFailure(tc.said); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Whatever an error says, the preview of its first 200 runes is its own, and never that of an error which differs in it.
func TestMatchesOwnerFailurePreviewProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SliceOfN(rapid.SampledFrom([]string{"stream", "error:", "503", "é", "过载", "…", "again\n", "a\tb"}), 60, 90)
		text := strings.Join(words.Draw(t, "error"), " ")
		row := textfmt.Clip(textfmt.OneLine("API Error: "+text), 200)
		b := TurnResumeBoundary{ownerFailure: failureText(proto.Item{Text: "API Error: " + text})}
		if !b.MatchesOwnerFailure(row) || !b.MatchesOwnerFailure(text) {
			t.Fatalf("the error does not match its own preview %q", row)
		}
		at := rapid.IntRange(0, 100).Draw(t, "at")
		if other := []rune(row); other[at] != 'x' {
			other[at] = 'x'
			if said := string(other); resumeFailureText(said) != resumeFailureText(row) && b.MatchesOwnerFailure(said) {
				t.Fatalf("the error matches another one's preview %q", said)
			}
		}
	})
}
