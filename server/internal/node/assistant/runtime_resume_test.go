package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOnlyALocalEmptySegmentOpensAgain(t *testing.T) {
	rows := recordtest.New(map[string]recordtest.Row{
		"empty":      {SegmentOperation: "segment", AwaitingFirstMessage: true},
		"on-runtime": {SegmentOperation: "segment", AwaitingFirstMessage: true, RuntimeAssistant: true},
		"said":       {SegmentOperation: "segment"},
		"whole":      {AwaitingFirstMessage: true},
	})
	for id, want := range map[string]bool{"empty": true, "on-runtime": false, "said": false, "whole": false, "unknown": false} {
		if st, _ := rows.Get(id); EmptySegment(st) != want {
			t.Errorf("EmptySegment(%s) = %v, want %v", id, !want, want)
		}
	}
	if settled, err := ResumeEmptySegment(t.Context(), "claude"); !settled || err != nil {
		t.Errorf("claude: settled=%v err=%v, want its reserved ID opened again", settled, err)
	}
	settled, err := ResumeEmptySegment(t.Context(), "codex")
	if coded, _ := err.(*rpc.Error); !settled || coded == nil || coded.Code != "missing_generation" {
		t.Errorf("codex: settled=%v err=%v, want missing_generation", settled, err)
	}
	if settled, err := ResumeEmptySegment(t.Context(), "traex"); settled || err != nil {
		t.Errorf("another agent: settled=%v err=%v, want the conversation treated as any other", settled, err)
	}
}

// A conversation no connected runtime takes waits for the runtime its record names, then for the one it was asked for
// with, then for one still starting. The launcher of the record and the one asked with count apart.
func TestAConversationWaitsForItsRuntime(t *testing.T) {
	rows := recordtest.New(map[string]recordtest.Row{
		"plain":  {Launcher: "work"},
		"engine": {EngineRuntime: "dsh"},
		"remote": {Launcher: "far", RemoteAgent: true},
	})
	for _, tc := range []struct {
		name                  string
		id                    string
		ofRuntime             bool
		launcher, asked       string
		managed, askedManaged bool
		starting              string
		runtime               string
		away                  bool
	}{
		{name: "a local record", id: "plain", launcher: "work"},
		{name: "a runtime's id on record", id: "plain", ofRuntime: true, launcher: "work", runtime: "work", away: true},
		{name: "the record's engine", id: "engine", runtime: "dsh", away: true},
		{name: "a remote agent", id: "remote", launcher: "far", runtime: "far", away: true},
		{name: "the record's launcher is managed", id: "plain", launcher: "work", managed: true, runtime: "work", away: true},
		{name: "the launcher asked with is managed, the record's is not", id: "plain", launcher: "work", asked: "dsh", askedManaged: true, runtime: "dsh", away: true},
		{name: "no record, a managed launcher", id: "none", launcher: "dsh", asked: "dsh", managed: true, askedManaged: true, runtime: "dsh", away: true},
		{name: "a runtime still starting", id: "none", ofRuntime: true, starting: "agy", runtime: "agy", away: true},
		{name: "a runtime starting, a local id", id: "none", starting: "agy"},
		{name: "nothing to wait for", id: "none", ofRuntime: true},
	} {
		st, recorded := rows.Get(tc.id)
		runtime, away := NewRuntimeResume(st, recorded, tc.ofRuntime, tc.launcher, tc.asked).
			Awaits(tc.managed, tc.askedManaged, tc.starting, tc.starting != "")
		if runtime != tc.runtime || away != tc.away {
			t.Errorf("%s: waits for %q, %v, want %q, %v", tc.name, runtime, away, tc.runtime, tc.away)
		}
	}
}
