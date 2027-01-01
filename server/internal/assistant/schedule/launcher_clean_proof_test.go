package schedule

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// proofHost records the id passed to StartTaskConversation and returns a fixed native session.
type proofHost struct {
	*fallbackHost
	agent     string
	startArg  string
	startText string
}

func (h *proofHost) StartTaskConversation(_ context.Context, _ Task, text string, ex TaskExecution, newID string) (proto.Session, error) {
	h.startArg = newID
	h.startText = text
	id := newID
	if id == "" {
		id = "native-" + h.agent
	}
	return proto.Session{MachineID: ex.MachineID, SessionID: id, Launcher: ex.Launcher}, nil
}

func TestTrustedRoundStartByLauncher(t *testing.T) {
	for _, tc := range []struct {
		name          string
		agent         string
		canName       bool
		wantNewID     bool
		wantEmptyText bool
		wantClean     bool
	}{
		{name: "codex empty thread", agent: "codex", canName: false, wantNewID: false, wantEmptyText: true, wantClean: true},
		{name: "claude names id", agent: "claude", canName: true, wantNewID: true, wantEmptyText: false, wantClean: true},
		{name: "agy ordinary start", agent: "agy", canName: false, wantNewID: false, wantEmptyText: false, wantClean: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			_, fh := newFallbackHarness(t, false, ctx)
			h := &proofHost{fallbackHost: fh, agent: tc.agent}
			c := NewWithFeatures(h, nil, nil, h.PushRoutine, WithTestPorts())
			c.sched.Loaded = true

			task := Task{ID: "deps", Title: "Deps", Prompt: "Update", Repeat: RepeatDaily, Time: "09:00", Enabled: true}
			task.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(task))
			c.sched.Tasks = []Task{task}
			ex := TaskExecution{MachineID: "mac", Launcher: tc.agent}

			sess, _, adopt, err := c.startScheduledConversation(ctx, task, task, "prompt", ex, tc.canName, tc.agent, false, &scheduledDispatchTracker{})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			if !adopt {
				t.Fatal("ordinary and native starts must be adopted")
			}
			if (h.startArg != "") != tc.wantNewID {
				t.Fatalf("start new_session_id=%q, want named=%v", h.startArg, tc.wantNewID)
			}
			if (h.startText == "") != tc.wantEmptyText {
				t.Fatalf("start text empty=%v, want %v", h.startText == "", tc.wantEmptyText)
			}
			if sess.SessionID == "" {
				t.Fatal("no session returned")
			}
			// Adopt as the adapter does, persisting the launcher and session binding.
			c.AdoptConversation(task.ID, false, sess.MachineID, sess.SessionID, ex.Launcher, ex)
			if got := c.OwnerRunCleanConversation(ctx, sess.MachineID, sess.SessionID); got != tc.wantClean {
				t.Fatalf("clean proof after adoption = %v, want %v", got, tc.wantClean)
			}
			// The next occurrence keeps the adopted conversation (the resume branch is launcher-independent).
			stored, ok := taskByID(c, task.ID)
			if !ok || stored.RunSessionID != sess.SessionID || stored.RunLauncher != tc.agent {
				t.Fatalf("binding not adopted: ok=%v %+v", ok, stored)
			}
		})
	}
}

func (fallbackModelsHost) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, false
}
