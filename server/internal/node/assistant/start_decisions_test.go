package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Codex or Traex conversation goes on by its thread: a send that finds no process resumes it without a transcript
// file, where Claude Code would start the conversation over.
func TestColdStartResumesByThreadWithoutATranscript(t *testing.T) {
	for _, tc := range []struct {
		agent                              string
		resume, freshRewind, hasTranscript bool
		want                               bool
	}{
		{agent: "codex", resume: true, want: true},
		{agent: "traex", resume: true, want: true},
		{agent: "claude", resume: true},
		{agent: "claude", resume: true, hasTranscript: true, want: true},
		{agent: "codex", hasTranscript: true},
		{agent: "claude", hasTranscript: true},
		{agent: "codex", resume: true, freshRewind: true},
		{agent: "traex", resume: true, freshRewind: true},
		{agent: "claude", resume: true, freshRewind: true, hasTranscript: true},
	} {
		if got := ColdStartResume(tc.agent, tc.resume, tc.freshRewind, tc.hasTranscript); got != tc.want {
			t.Errorf("%+v: resume = %v", tc, got)
		}
	}
}

// A conversation that resumes without naming its origin keeps an empty execution.Origin: the resolved one decides the
// workspace, or the owner's Inbox would get the ordinary conversation's memory directory.
func TestCodexStartTakesTheResolvedOrigin(t *testing.T) {
	for name, tc := range map[string]struct {
		execution modelswitch.Execution
		origin    string
		marked    bool
		want      bool
	}{
		"inbox from the record":    {origin: modelswitch.OriginInbox, want: true},
		"inbox named by the send":  {execution: modelswitch.Execution{Origin: modelswitch.OriginInbox}, origin: modelswitch.OriginInbox, want: true},
		"ordinary":                 {},
		"a visitor of the send":    {execution: modelswitch.Execution{Visitor: true}, want: true},
		"a visitor of the session": {marked: true, want: true},
	} {
		plan, err := PlanCodexStart(tc.execution, tc.origin, tc.marked, false, true)
		if err != nil || plan.UseRealWorkspace != tc.want || plan.Visitor != (tc.marked || tc.execution.Visitor) {
			t.Errorf("%s: %+v, %v", name, plan, err)
		}
	}
}

func TestCodexStartNeedsTheVisitorsNewID(t *testing.T) {
	visitor := modelswitch.Execution{Visitor: true}
	if _, err := PlanCodexStart(visitor, "", false, false, false); !errors.Is(err, nodekit.ErrVisitorMismatch) {
		t.Fatalf("a new visitor without an id: %v", err)
	}
	visitor.StartupContext = sessionassistant.WithNewID(context.Background(), "visitor-id")
	plan, err := PlanCodexStart(visitor, "", false, true, false)
	if err != nil || plan.VisitorID != "visitor-id" {
		t.Fatalf("new visitor: %+v, %v", plan, err)
	}
	if plan.Execution.StartupContext != nil || plan.Execution.SessionProfile != assistantwire.SessionProfileRouter {
		t.Fatalf("the process keeps %+v", plan.Execution)
	}
}

func TestClaudeStartIsolation(t *testing.T) {
	for name, tc := range map[string]struct {
		guest, visitor, router, spare, resumeTools bool
		wantVisitor, wantRouter                    bool
		refused                                    bool
		mode, key                                  string
		visitorTools                               bool
	}{
		"ordinary":               {mode: proto.ModeBypass, key: "key"},
		"ordinary spare":         {spare: true, key: "key"},
		"visitor":                {visitor: true, wantVisitor: true, visitorTools: true, mode: proto.ModeBypass},
		"visitor spare":          {visitor: true, spare: true, wantVisitor: true, visitorTools: true, refused: true},
		"router":                 {router: true, wantRouter: true, visitorTools: true},
		"router spare":           {router: true, spare: true, wantRouter: true, visitorTools: true, refused: true},
		"both are a visitor":     {visitor: true, router: true, wantVisitor: true, visitorTools: true, mode: proto.ModeBypass},
		"a guest is neither":     {guest: true, visitor: true, router: true, mode: proto.ModeBypass, key: "key"},
		"a resumed turn's tools": {visitor: true, resumeTools: true, wantVisitor: true, mode: proto.ModeBypass},
	} {
		visitor, router := IsolateStart(tc.guest, tc.visitor, false, false, tc.router)
		if visitor != tc.wantVisitor || router != tc.wantRouter {
			t.Errorf("%s: visitor %v, router %v", name, visitor, router)
		}
		if err := ValidateWarmIsolation(visitor, router, tc.spare, ""); (err != nil) != tc.refused {
			t.Errorf("%s: %v", name, err)
		}
		plan := NewClaudeStart(visitor, router, false, tc.spare, tc.resumeTools, proto.ModeBypass)
		if plan.StartMode != tc.mode || plan.ReuseKey("key") != tc.key || plan.VisitorTools != tc.visitorTools || plan.TurnResumeTools != tc.resumeTools {
			t.Errorf("%s: %+v, key %q", name, plan, plan.ReuseKey("key"))
		}
	}
}
