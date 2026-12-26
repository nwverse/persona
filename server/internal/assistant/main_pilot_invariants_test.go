package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// onFirstMainSend runs do once, with no fake lock held, as the first message of a new main conversation reaches the node.
func onFirstMainSend(f *fakeHub, do func()) {
	f.mu.Lock()
	f.beforeAssistantSend = do
	f.mu.Unlock()
}

func TestMainPilotSupersededStart(t *testing.T) {
	for name, build := range map[string]func(*testing.T, *fakeHub) *Service{"store": newTestService, "no store": newStorelessService} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			s := build(t, f)
			idleRotationFixture(t, s, f, time.Now().UTC())
			task, err := s.newTodo(ctx, "Review the draft", "", "conv1", "", true)
			if err != nil {
				t.Fatal(err)
			}
			if old, carried, err := s.newMain(ctx, true, "conv1"); err != nil || old != "conv1" || !carried {
				t.Fatalf("new main: %q %v %v", old, carried, err)
			}
			before := s.loadHandoff(ctx)
			onFirstMainSend(f, func() {
				if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Main, v.MainMachineID = "chosen", "server"; return nil }); err != nil {
					t.Error(err)
				}
			})
			sess, err := s.startMain(ctx, StartParams{Text: "Continue"})
			if err != nil || sess.SessionID == "" {
				t.Fatalf("superseded start: %+v %v", sess, err)
			}
			if got := s.settings(ctx).Main; got != "chosen" {
				t.Errorf("superseded start overwrote the selection: %q", got)
			}
			if got := s.loadHandoff(ctx); got.From != "conv1" || got.Summary != before.Summary || len(got.Recent) != 1 {
				t.Errorf("superseded start consumed the handoff: %+v", got)
			}
			if got := todoNow(s, task.ID); got.Origin != "conv1" {
				t.Errorf("superseded start took the task: %q", got.Origin)
			}
		})
	}
}

func TestMainPilotRotationIsBusyDuringAStart(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	row := idleRotationFixture(t, s, f, now)
	row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
	f.setSessions("server", row)
	sending, resume := make(chan struct{}), make(chan struct{})
	onFirstMainSend(f, func() { close(sending); <-resume })
	started, cleared := make(chan string, 1), make(chan error, 1)
	go func() {
		sess, err := s.startMain(t.Context(), StartParams{Text: "Hello"})
		if err != nil {
			t.Error(err)
		}
		started <- sess.SessionID
	}()
	select {
	case <-sending:
	case <-time.After(10 * time.Second):
		t.Fatal("the start did not reach the node")
	}
	if _, err := s.rotateMainIfIdle(t.Context(), now, &mainRotationHistory{}); rotationErrorCode(err) != "busy" {
		t.Errorf("rotation during a start: %v", err)
	}
	go func() { _, err := s.clearMain(t.Context(), "conv1"); cleared <- err }()
	close(resume)
	id := <-started
	// The clear names conv1: it wins only if it ran before the start took the lock, which it did not.
	if err := <-cleared; rotationErrorCode(err) != "main_changed" || s.settings(t.Context()).Main != id || s.isArchived("conv1") {
		t.Errorf("clear crossed the start: %v main=%q", err, s.settings(t.Context()).Main)
	}
}

func TestMainPilotFailedProfileSaveKeepsMain(t *testing.T) {
	for name, act := range map[string]func(context.Context, *Service) error{
		"new":   func(ctx context.Context, s *Service) error { _, _, err := s.newMain(ctx, true, "conv1"); return err },
		"clear": func(ctx context.Context, s *Service) error { _, err := s.clearMain(ctx, "conv1"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			failed, failing := errors.New("profile not saved"), false
			st := &memOver{memStore: &memStore{}}
			st.putSettings = func(ctx context.Context, values map[string]any) error {
				if _, ok := values[settingsKey]; ok && failing {
					return failed
				}
				return st.memStore.PutSettings(ctx, values)
			}
			st.putSetting = func(ctx context.Context, key string, v any) error {
				if key == settingsKey && failing {
					return failed
				}
				return st.memStore.PutSetting(ctx, key, v)
			}
			f := newFakeHub().withMachine()
			s := newServiceOn(t, f, st)
			idleRotationFixture(t, s, f, time.Now().UTC())
			failing = true
			if err := act(t.Context(), s); !errors.Is(err, failed) {
				t.Fatalf("error = %v", err)
			}
			failing = false
			if s.settings(t.Context()).Main != "conv1" || s.isArchived("conv1") {
				t.Error("a failed save moved the main conversation")
			}
		})
	}
}

func TestMainPilotStoredBytes(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())
	at := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	h := mainHandoff{From: "old", MachineID: "server", Until: at, For: "new", FromEngine: "codex", NativeSessionID: "n", TranscriptPath: "/t",
		FromLauncher: "l", FromModel: "m", Summary: "s", SummarySource: "x", SummaryFallback: "f", OpenTodos: "o", WorkflowProtocols: "w", Partial: true,
		Pick: &models.ModelPick{MachineID: "server", Launcher: "claude", Model: "p", At: at}}
	h.Recent = append(h.Recent, struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}{"user", "hi"})
	for _, tc := range []struct {
		h    mainHandoff
		want string
	}{
		{mainHandoff{}, `{"from":"","machine_id":"","until":"0001-01-01T00:00:00Z"}`},
		{h, `{"from":"old","machine_id":"server","until":"2026-12-01T02:03:04Z","for":"new","from_engine":"codex","native_session_id":"n","transcript_path":"/t","from_launcher":"l","from_model":"m","summary":"s","summary_source":"x","summary_fallback":"f","open_todos":"o","workflow_protocols":"w","partial":true,"recent":[{"role":"user","text":"hi"}],"pick":{"machine_id":"server","launcher":"claude","model":"p","at":"2026-12-01T02:03:04Z"}}`},
	} {
		if err := s.saveHandoff(ctx, tc.h); err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		if ok, err := s.store().Setting(ctx, mainHandoffKey, &raw); err != nil || !ok || string(raw) != tc.want {
			t.Errorf("stored %s (%v %v)\nwant   %s", raw, ok, err, tc.want)
		}
	}
	// The revision is a digest of the selection and a seed; receipts already stored compare against it.
	if got := (Settings{Main: "main", MainMachineID: "server"}).mainStamp("seed"); got != "e04a966f52dbae7b6a84dde7c860ad0c1b95f99cfda700a299f9811f08603b80" {
		t.Errorf("stamp = %s", got)
	}
}
