package assistant

import (
	"context"
	"errors"
	"testing"
)

type emptySegmentFake struct{ agent, runtime string }

func (f emptySegmentFake) W122SegmentRefusal(code, _ string) error     { return errors.New(code) }
func (f emptySegmentFake) SegmentRuntime(launcher string) bool         { return launcher == f.runtime }
func (f emptySegmentFake) SegmentAgent(context.Context, string) string { return f.agent }

func TestEmptySegment(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		agent                 string
		empty, retired, there bool // there: a connected runtime runs the launcher
		known, reopens        bool
		code                  string
	}{
		{name: "claude", agent: "claude", empty: true, known: true, reopens: true},
		{name: "retired claude", agent: "claude", empty: true, retired: true, known: true},
		{name: "codex", agent: "codex", empty: true, known: true, code: "missing_generation"},
		{name: "another agent", agent: "agy", empty: true},
		{name: "a runtime's", agent: "claude", empty: true, there: true},
		{name: "has had a message", agent: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := emptySegmentFake{agent: tc.agent}
			if tc.there {
				d.runtime = "team"
			}
			s := NewW122SegmentState(true, tc.retired, W122SegmentEpochState{}).WithEmpty(tc.empty, "team")
			known, err := EmptySegmentResumable(t.Context(), d, s)
			code := ""
			if err != nil {
				code = err.Error()
			}
			if reopens := EmptySegmentReopens(t.Context(), d, s); known != tc.known || code != tc.code || reopens != tc.reopens {
				t.Fatalf("known %v (%q), reopens %v", known, code, reopens)
			}
		})
	}
}
