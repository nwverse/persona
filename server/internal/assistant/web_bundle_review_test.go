package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type webBundleReviewDevices struct {
	fakeDevices
	call func(machine, method string, params json.RawMessage) (json.RawMessage, error)
}

func (*webBundleReviewDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id}, id == "server"
}

func (n *webBundleReviewDevices) CallNode(_ context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return n.call(machine, method, params)
}

func TestWebBundleReviewUsesConfiguredAgentAndBoundComputer(t *testing.T) {
	ctx := context.Background()
	hub := newFakeHub().withMachine()
	hub.hello.Assistant.Launcher = "fixture-launcher"
	trust := &trustStore{pending: []string{"server"}}
	nodes := &webBundleReviewDevices{}
	s := New(Options{Hub: hub, Devices: nodes, Trust: trust})
	if _, _, err := s.webBundleReviewer(ctx); err == nil {
		t.Fatal("an unconfirmed computer could receive the snapshot")
	}
	trust.set(nil, nil)
	machine, run, err := s.webBundleReviewer(ctx)
	if err != nil || machine != "server" {
		t.Fatalf("configured reviewer: %q %v", machine, err)
	}
	binding := extwire.WebBundleReviewBinding{Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
		Manager: s.id,
	}}, MachineID: wireids.MachineID(machine), JobID: "review-job", SessionID: extwire.WebBundleReviewSessionID([10]byte{3}), RunID: "review-run"}
	var otherRun bool
	nodes.call = func(mid, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p extwire.WebBundleNodeReview
		if err := json.Unmarshal(raw, &p); err != nil || p.Launcher != "fixture-launcher" || mid != machine || method != extwire.DeviceWebBundleReview || p.Run.Job.Binding != binding {
			t.Fatalf("dispatched review: %s %s %+v %v", mid, method, p, err)
		}
		done := extwire.WebBundleReviewCompletion{Binding: p.Run.Job.Binding, Result: extwire.WebBundleReviewResult{
			Verdict: extwire.WebBundlePass, Summary: "Review complete.", Findings: []string{},
		}}
		if otherRun {
			done.Binding.RunID = "different-run"
		}
		return json.Marshal(done)
	}
	job := extwire.WebBundleReviewRun{Job: extwire.WebBundleReviewJob{Binding: binding}}
	if got := run(ctx, job); got.Verdict != extwire.WebBundlePass {
		t.Fatalf("bound completion: %+v", got)
	}
	otherRun = true
	if got := run(ctx, job); got.Verdict != extwire.WebBundleIncomplete {
		t.Fatalf("a different run issued a verdict: %+v", got)
	}
	trust.set(nil, errors.New("unknown trust"))
	nodes.call = func(string, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("snapshot sent after trust became unknown")
		return nil, nil
	}
	if got := run(ctx, job); got.Verdict != extwire.WebBundleIncomplete {
		t.Fatalf("unknown node trust: %+v", got)
	}
}

func TestWebBundleReviewSessionCannotUseOrdinaryAssistantActions(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := context.Background()
	sid := string(extwire.WebBundleReviewSessionID([10]byte{10}))
	tools := s.sessionMCPTools(ctx, "server", sid, true, false)
	if len(tools) != 0 {
		t.Fatalf("review tool listing: %+v", tools)
	}
	for _, tool := range []string{"extension_install", "agent_start", "secret_store", "workspace_read"} {
		if got := s.mcpCallWithOrigin(ctx, "server", sid, tool, json.RawMessage(`{}`), true, ""); !got.IsError {
			t.Fatalf("review could call %s: %+v", tool, got)
		}
		if got := s.Tool(ctx, ToolCall{Name: tool, MachineID: "server", SessionID: sid}); !got.IsError {
			t.Fatalf("review could address %s directly: %+v", tool, got)
		}
	}
	if _, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sid, Params: map[string]any{"text": "Hello"}}); err == nil {
		t.Fatal("ordinary conversation send accepted the review session")
	}
	if _, err := s.AgentResumeParams(ctx, AgentResumeParams{MachineID: "server", SessionID: sid}); err == nil {
		t.Fatal("ordinary Agent resume accepted the review session")
	}
	if err := s.conversationParamsAvailable(ctx, "server", map[string]any{"resume_session_id": sid}); err == nil {
		t.Fatal("session start accepted a review session as its source")
	}
}
