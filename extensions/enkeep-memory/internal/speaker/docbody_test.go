package speaker

import (
	"reflect"
	"strings"
	"testing"
)

func TestOwnBodyLines(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []bool // one per non-blank line
	}{
		{"plain prose", "First paragraph about beds.\n\nSecond paragraph about paths.", []bool{true, true}},
		{"blank lines and padding are skipped", "\n\n  Alpha line.  \r\n\r\n   \nBeta line.\n", []bool{true, true}},
		{"markdown quote block", "Intro line.\n> Quoted sentence from a handbook.\n> Another quoted sentence.\n\nMy own reply.", []bool{true, false, false, true}},
		{"lazy continuation stays in the quote", "> Quoted first line\ncontinues without a marker\n\nOwn text after the blank.", []bool{false, false, true}},
		{"a blank line ends the quote", "> Quoted line\n\nNot quoted line.", []bool{false, true}},
		{"a heading or list item ends the quote paragraph", "> Quoted line\n# Own heading\n> Quoted again\n- own list item", []bool{false, true, false, true}},
		{"an indented quote marker, and the line that follows it with no blank", "   > indented quote\nline that follows", []bool{false, false}},
		{"forwarded message marks the rest", "My intro.\n---------- Forwarded message ----------\nFrom a neighbour.\nSubject of the note.\n\nStill forwarded.", []bool{true, false, false, false, false}},
		{"original message separator", "Short answer.\n-----Original Message-----\nQuestion text.", []bool{true, false, false}},
		{"dashed chinese forward separators", "My note before.\n----- 原始邮件 -----\nOriginal line.\n\nStill forwarded.", []bool{true, false, false, false}},
		{"dashed chinese forwarded mail separator", "Intro.\n--- 转发的邮件 ---\nForwarded line.", []bool{true, false, false}},
		{"reply lead-in with marked quote only excludes the quote block", "Thanks, agreed.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n> Is the bed ready?\n\nYes, it is.", []bool{true, false, false, true}},
		{"unmarked reply under a lead-in runs to end when no heading follows", "Thanks, agreed.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\nIs the bed ready?\nIt was dug on Monday.\n\nSecond paragraph of the reply.", []bool{true, false, false, false, false}},
		{"unmarked reply after blank line runs to next heading", "On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n\nUnmarked reply paragraph.\nSecond line of it.\n\n# My Own Notes\nOwn line after.", []bool{false, false, false, true, true}},
		{"reply lead-in followed directly by a list is excluded until next heading", "Thanks.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n- First item from Sam\n- Second item from Sam\n\nStill Sam's reply.\n# My Notes\nMy own takeaway.", []bool{true, false, false, false, false, true, true}},
		{"a heading right after a lead-in is the author's", "On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n\n# My own heading", []bool{false, true}},
		{"a localized lead-in", "Agreed.\n在 2026年3月3日 10:00, Sam Example 写道：\nIs the bed ready?", []bool{true, false, false}},
		{"stamped chat excerpt runs until blank line", "Pasted from the garden group:\n10:02 Sam Example: the beds are ready\n10:03 Kim Sample: I will water them\nContinuation of Kim's message.\n\nMy takeaway is to water daily.", []bool{true, false, false, false, true}},
		{"dated chat line and continuation lines until blank line or heading", "Group excerpt:\n2026-03-03 10:02 Sam Example: first line of message\nsecond line without a timestamp\nthird line of the same message\n\nMy own takeaway.\n[2026/03/03 10:05:12] Kim Sample: another line\nwrapped detail\n# Next Steps\nMy own action.", []bool{true, false, false, false, true, false, false, true, true}},
		{"name and dated timestamp header with message lines", "Copied chat:\nSam Example 2026-03-03 10:02\nFirst line from Sam.\nSecond line from Sam.\n\nMy own follow-up.", []bool{true, false, false, false, true}},
		{"bracketed stamps run until blank line", "[10:02] Sam Example: ready\nMore from Sam.\n\nOwn takeaway.", []bool{false, false, true}},
		{"a pasted conversation of two names", "Sam: shall we plant?\nKim: yes, tomorrow\nWe agreed to plant tomorrow.", []bool{false, false, true}},
		{"a single labeled line is the author's", "Note: water the beds early.\nPlain line follows.", []bool{true, true}},
		{"the same label repeated is a list, not a dialogue", "Task: dig the bed\nTask: sow the seeds", []bool{true, true}},
		{"labeled lines apart are the author's", "Goal: a fuller bed\n\nRisk: late frost", []bool{true, true}},
		{"list items are the author's", "- First tip\n- Second tip\n1. Third tip", []bool{true, true, true}},
		{"backtick fence", "Intro line.\n```\nSam: pasted line\nlog output here\n```\nOutro line.", []bool{true, false, false, false, false, true}},
		{"tilde fence with an info string", "Intro.\n~~~go\nfmt.Println(1)\n~~~\nOutro.", []bool{true, false, false, false, true}},
		{"a quote marker inside a fence does not flip the quote state", "```\n> inside the fence\n```\nOwn line right after.", []bool{false, false, false, true}},
		{"a longer fence is not closed by a shorter one", "````\n```\nstill code\n````\nOwn.", []bool{false, false, false, false, true}},
		{"a fence never closed runs to the end", "Own intro.\n```\ncode line one\ncode line two", []bool{true, false, false, false}},
		{"a fence with a blank line inside", "```\ncode one\n\ncode two\n```\nOwn.", []bool{false, false, false, false, true}},
		{"yaml front matter", "---\ntitle: Sample plan\ntags:\n  - beds\n---\nThe body starts here.", []bool{false, false, false, false, false, true}},
		{"a lone rule is not front matter", "---\nOwn text under a rule.\n\nMore own text.\n---\nTail.", []bool{true, true, true, true, true}},
		{"fullwidth quote marker", "＞ quoted with a fullwidth marker\n\nOwn.", []bool{false, true}},
	}
	for _, tc := range cases {
		got := OwnBodyLines(tc.body)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClassifyBodyLinesGhostwriting(t *testing.T) {
	t.Run("multi-line drafted body with trailing footer marks whole doc ghost", func(t *testing.T) {
		body := strings.Join([]string{
			"# Garden Plan",
			"First drafted paragraph explaining the layout.",
			"Second drafted paragraph explaining watering.",
			"",
			"Third drafted paragraph with milestones.",
			"Fourth drafted paragraph with budget notes.",
			"Fifth drafted paragraph wrapping up.",
			"🤖 Generated with [Claude Code](https://claude.com/claude-code)",
		}, "\n")
		own, ghost := ClassifyBodyLines(body)
		if len(own) != 7 {
			t.Fatalf("len(own) = %d, want 7", len(own))
		}
		for i := range own {
			if own[i] || !ghost[i] {
				t.Errorf("line %d: own=%v ghost=%v, want false/true", i, own[i], ghost[i])
			}
		}
	})

	t.Run("opening handoff framing marks whole doc ghost", func(t *testing.T) {
		body := "Here is the draft summary you can forward to the team:\n\nPoint one about the shed.\nPoint two about the trellis."
		own, ghost := ClassifyBodyLines(body)
		for i := range own {
			if own[i] || !ghost[i] {
				t.Errorf("line %d: own=%v ghost=%v, want false/true", i, own[i], ghost[i])
			}
		}
	})

	t.Run("middle prose mentioning AI generation keeps whole doc own", func(t *testing.T) {
		body := "Opening notes on our garden handbook.\n\nWe reviewed AI-generated drafts during the trial and decided to write every section manually.\n\nClosing notes on spring planting."
		own, ghost := ClassifyBodyLines(body)
		wantOwn := []bool{true, true, true}
		wantGhost := []bool{false, false, false}
		if !reflect.DeepEqual(own, wantOwn) || !reflect.DeepEqual(ghost, wantGhost) {
			t.Errorf("got own=%v ghost=%v, want %v / %v", own, ghost, wantOwn, wantGhost)
		}
	})

	t.Run("middle ghostwriting trace excludes only its paragraph", func(t *testing.T) {
		body := strings.Join([]string{
			"Opening line 1 of my own notes.",
			"Opening line 2 of my own notes.",
			"Opening line 3 of my own notes.",
			"Opening line 4 of my own notes.",
			"Opening line 5 of my own notes.",
			"",
			"Sample paragraph pasted from a test run.",
			"Drafted by Claude for comparison.",
			"",
			"Closing line 1 of my own decision.",
			"Closing line 2 of my own decision.",
			"Closing line 3 of my own decision.",
			"Closing line 4 of my own decision.",
			"Closing line 5 of my own decision.",
		}, "\n")
		own, ghost := ClassifyBodyLines(body)
		if len(own) != 12 {
			t.Fatalf("len(own) = %d, want 12", len(own))
		}
		for i := 0; i < 5; i++ {
			if !own[i] || ghost[i] {
				t.Errorf("opening line %d: own=%v ghost=%v, want true/false", i, own[i], ghost[i])
			}
		}
		for i := 5; i < 7; i++ {
			if own[i] || !ghost[i] {
				t.Errorf("middle ghost line %d: own=%v ghost=%v, want false/true", i, own[i], ghost[i])
			}
		}
		for i := 7; i < 12; i++ {
			if !own[i] || ghost[i] {
				t.Errorf("closing line %d: own=%v ghost=%v, want true/false", i, own[i], ghost[i])
			}
		}
	})

	t.Run("long user-authored doc with numbered lists stays own", func(t *testing.T) {
		var lines []string
		lines = append(lines, "# Spring Garden Checklist")
		for i := 1; i <= 15; i++ {
			lines = append(lines, "1. Step detail about preparing the soil beds, checking compost moisture, and labeling the seed trays.")
		}
		own, ghost := ClassifyBodyLines(strings.Join(lines, "\n"))
		for i := range own {
			if !own[i] || ghost[i] {
				t.Errorf("line %d: own=%v ghost=%v, want true/false", i, own[i], ghost[i])
			}
		}
	})
}

func TestOwnBodyLinesEmpty(t *testing.T) {
	if got := OwnBodyLines("  \n\n "); len(got) != 0 {
		t.Errorf("got %v for a blank body", got)
	}
}
