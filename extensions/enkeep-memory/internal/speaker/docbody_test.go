package speaker

import (
	"reflect"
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
		{"reply lead-in", "Thanks, agreed.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n> Is the bed ready?", []bool{true, false, false}},
		{"stamped chat excerpt", "Pasted from the garden group:\n10:02 Sam Example: the beds are ready\n10:03 Kim Sample: I will water them\nMy takeaway is to water daily.", []bool{true, false, false, true}},
		{"bracketed stamps", "[10:02] Sam Example: ready\nOwn takeaway.", []bool{false, true}},
		{"a pasted conversation of two names", "Sam: shall we plant?\nKim: yes, tomorrow\nWe agreed to plant tomorrow.", []bool{false, false, true}},
		{"a single labeled line is the author's", "Note: water the beds early.\nPlain line follows.", []bool{true, true}},
		{"the same label repeated is a list, not a dialogue", "Task: dig the bed\nTask: sow the seeds", []bool{true, true}},
		{"labeled lines apart are the author's", "Goal: a fuller bed\n\nRisk: late frost", []bool{true, true}},
		{"list items are the author's", "- First tip\n- Second tip\n1. Third tip", []bool{true, true, true}},
		{"fullwidth quote marker", "\uff1e quoted with a fullwidth marker\n\nOwn.", []bool{false, true}},
	}
	for _, tc := range cases {
		got := OwnBodyLines(tc.body)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOwnBodyLinesEmpty(t *testing.T) {
	if got := OwnBodyLines("  \n\n "); len(got) != 0 {
		t.Errorf("got %v for a blank body", got)
	}
}
