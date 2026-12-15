package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func mainTargetFixture(t *testing.T) (*Service, assistantwire.DeploymentFailure) {
	t.Helper()
	s, _ := newQuietService(t)
	// The reporting node is the machine that routes the main conversation.
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "box"
		v.MainMachineID = "box"
		v.Main = "conv1"
	})
	f := assistantwire.DeploymentFailure{
		Target:      assistantwire.DeploymentFailureTargetMain,
		Batch:       "batch-main-1",
		Stage:       "batch-check",
		Log:         "/tmp/deploy-main.log",
		PRs:         []string{"#32759"},
		Fingerprint: "whole-batch-fp-1",
		Summary:     "batch-check build failed",
	}
	return s, f
}

func TestDeploymentFailureMainWakesResolvedMain(t *testing.T) {
	s, f := mainTargetFixture(t)
	ctx := context.Background()
	status, err := s.reportDeploymentFailure(ctx, "box", f, time.Now().UTC())
	if err != nil || status != "queued" {
		t.Fatalf("status=%s err=%v", status, err)
	}
	s.relays.mu.Lock()
	q := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
	s.relays.mu.Unlock()
	if len(q) != 1 {
		t.Fatalf("main queue len=%d", len(q))
	}
	for _, want := range []string{f.Batch, f.Stage, f.Log, "#32759", f.Summary, "主对话"} {
		if !strings.Contains(q[0].Text, want) {
			t.Errorf("main wake missing %q in %s", want, q[0].Text)
		}
	}
	if q[0].From != deploymentFailureFromMain || q[0].Tool != "deployment_failure" {
		t.Fatalf("bad relay attribution from=%q tool=%q", q[0].From, q[0].Tool)
	}
}

func TestDeploymentFailureMainRejectsOtherMachine(t *testing.T) {
	s, f := mainTargetFixture(t)
	status, err := s.reportDeploymentFailure(context.Background(), "other-box", f, time.Now())
	if err != nil || status != "unowned" {
		t.Fatalf("other machine status=%s err=%v", status, err)
	}
	if s.queuedFor("conv1") != 0 {
		t.Fatal("a non-routing machine injected into the main conversation")
	}
}

func TestDeploymentFailureMainWithoutConfiguredMain(t *testing.T) {
	s, f := mainTargetFixture(t)
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	status, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now())
	if err != nil || status != "unowned" {
		t.Fatalf("empty main status=%s err=%v", status, err)
	}
}

func TestDeploymentFailureInvalidTargetRejected(t *testing.T) {
	s, f := mainTargetFixture(t)
	f.Target = "some-conversation-id"
	if _, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now()); err == nil {
		t.Fatal("arbitrary target must be rejected")
	}
}

func TestDeploymentFailureMainDeduplicatesAndReoccurs(t *testing.T) {
	s, f := mainTargetFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now); err != nil || status != "queued" {
		t.Fatalf("first=%s %v", status, err)
	}
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(time.Hour)); err != nil || status != "duplicate" {
		t.Fatalf("duplicate=%s %v", status, err)
	}
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(25*time.Hour)); err != nil || status != "queued" {
		t.Fatalf("reoccurrence=%s %v", status, err)
	}
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	if got := len(s.relays.st.Queue["conv1"]); got != 2 {
		t.Fatalf("main queue=%d want 2", got)
	}
}

func TestDeploymentFailureMainIdentityIsSeparateFromTodo(t *testing.T) {
	s, f := mainTargetFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	// Same fingerprint string, different route identity must not collide.
	todo := assistantwire.DeploymentFailure{
		TodoID: wireids.TodoID("todo_x"), Target: "", Batch: f.Batch, Stage: f.Stage, Log: f.Log,
		Fingerprint: f.Fingerprint, Summary: f.Summary,
	}
	// No bound agent for todo_x -> unowned, but the main route must still queue.
	if status, _ := s.reportDeploymentFailure(ctx, "box", todo, now); status != "unowned" {
		t.Fatalf("todo without binding should be unowned, got %s", status)
	}
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now); err != nil || status != "queued" {
		t.Fatalf("main after todo unowned=%s %v", status, err)
	}
}
