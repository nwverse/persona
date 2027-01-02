package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// effortIntegSessionHub is the fake hub surface the effort tests seed and hand to the service.
type effortIntegSessionHub interface {
	assistant.Hub
	setSessions(machine string, list ...proto.Session)
}

// effortIntegSession is an idle Claude session on box advertising the given effort levels.
func effortIntegSession(id string, efforts []string) proto.Session {
	return proto.Session{
		SessionID: id, MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "effort",
		Status: proto.StatusIdle, State: proto.StateIdle,
		Capabilities: &proto.SessionCapabilities{Send: true, Modes: proto.Bool(true)},
		Efforts:      efforts,
	}
}

// effortIntegService builds the service on the isolated manager DB with the main conversation conv1.
func effortIntegService(t *testing.T, hub effortIntegSessionHub) *assistant.Service {
	t.Helper()
	s, _ := effortIntegServiceDB(t, hub)
	return s
}

func effortIntegServiceDB(t *testing.T, hub effortIntegSessionHub) (*assistant.Service, *db.DB) {
	t.Helper()
	pg := openIsolatedManagerDB(t)
	if err := pg.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/u/.persona/assistant",
	})
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return pg },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })
	return svc, pg
}

// effortIntegModesFailHub answers session.modes with a queued effort while marking the row failed, as a node does
// when the queued switch cannot apply.
type effortIntegModesFailHub struct {
	*resumeFakeHub
	failed proto.Session
}

func (h *effortIntegModesFailHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionModes {
		failed := h.failed
		failed.EffortChangeFailed = true
		failed.PendingEffort = nil
		h.setSessions("box", failed)
		return json.RawMessage(`{"ok":true,"changed":true,"pending_effort":"high"}`), nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

// An effort the runtime does not advertise is dropped and the message still goes out with a notice.
func TestEffortIntegUnsupportedEffortStrippedAndSent(t *testing.T) {
	hub := newResumeFakeHub()
	hub.setSessions("box", effortIntegSession("e00001", []string{"low"}))
	s := effortIntegService(t, hub)

	res, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "e00001", "text": "hi", "effort": "high",
	})
	if err != nil {
		t.Fatalf("unsupported effort must not block the send: %v", err)
	}
	if !strings.Contains(res, "does not support effort") || !strings.Contains(res, "high") {
		t.Fatalf("receipt missing the drop notice: %s", res)
	}
	if n := len(hub.sends); n != 1 {
		t.Fatalf("sent %d messages, want 1", n)
	}
}

// A queued effort that fails to settle no longer withholds the message: it is sent with a notice.
func TestEffortIntegFailedEffortStillSends(t *testing.T) {
	sess := effortIntegSession("e00002", nil) // advertised by the runtime through the queued modes reply instead
	hub := &effortIntegModesFailHub{resumeFakeHub: newResumeFakeHub(), failed: sess}
	hub.setSessions("box", sess)
	s := effortIntegService(t, hub)

	res, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "e00002", "text": "hi", "effort": "high",
	})
	if err != nil {
		t.Fatalf("failed effort must not block the send: %v", err)
	}
	if !strings.Contains(res, "may not have taken effect") {
		t.Fatalf("receipt missing the effort notice: %s", res)
	}
	if n := len(hub.sends); n != 1 {
		t.Fatalf("sent %d messages, want 1", n)
	}
}

// effortIntegRefusingHub fails session.modes after running during, as a slow node call that ends in an error.
type effortIntegRefusingHub struct {
	*resumeFakeHub
	during func()
}

func (h *effortIntegRefusingHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionModes {
		h.during()
		return nil, errors.New("the node gave up")
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

// A refused effort change sends the message with a notice, unless the sender lost the Agent while the call ran.
func TestEffortIntegRefusedEffortRechecksCustody(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(map[bool]string{false: "kept", true: "revoked"}[revoked], func(t *testing.T) {
			hub := &effortIntegRefusingHub{resumeFakeHub: newResumeFakeHub(), during: func() {}}
			hub.setSessions("box", effortIntegSession("e00003", nil))
			s, pg := effortIntegServiceDB(t, hub)
			hub.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"},
				proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"})
			now := time.Now().UTC()
			if err := pg.CreateTodo(t.Context(), db.TodoRow{ID: "todo_effort", Title: "Effort", Origin: "conv2", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if err := pg.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: "todo_effort", Supervisor: "conv2", Reviews: json.RawMessage(`[]`), UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if _, err := pg.LinkTodoAgent(t.Context(), "todo_effort", "box", "e00003", "Effort", "/code/desk", "claude", "", now); err != nil {
				t.Fatal(err)
			}
			if revoked {
				hub.during = func() {
					if res, err := runToolJSON(t, s, "conv1", "agent_transfer", map[string]any{"machine": "box", "session_id": "e00003", "supervisor": "conv1"}); err != nil {
						t.Errorf("transfer = %q, %v", res, err)
					}
				}
			}

			res, err := runToolJSON(t, s, "conv2", "agent_send", map[string]any{
				"machine": "box", "session_id": "e00003", "text": "hi", "effort": "high",
			})
			if revoked {
				if err == nil || !strings.Contains(err.Error(), "changed while updating effort") || len(hub.sends) != 0 {
					t.Fatalf("revoked send = %q, err = %v, sends = %d", res, err, len(hub.sends))
				}
				return
			}
			if err != nil || !strings.Contains(res, "effort high may not have taken effect (") || !strings.Contains(res, "the node gave up); the message is sent as usual.") || len(hub.sends) != 1 {
				t.Fatalf("kept send = %q, err = %v, sends = %d", res, err, len(hub.sends))
			}
		})
	}
}

// effortIntegLateHub queues the effort, reports that the change failed although the session already runs it, and refuses
// the message. It keeps the efforts it was asked for.
type effortIntegLateHub struct {
	*resumeFakeHub
	session proto.Session
	asked   []string
}

func (h *effortIntegLateHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceSessionModes:
		var in struct{ Effort string }
		_ = json.Unmarshal(p.Params, &in)
		h.asked = append(h.asked, in.Effort)
		late := h.session
		late.Effort, late.EffortChangeFailed = in.Effort, true
		h.setSessions("box", late)
		return json.RawMessage(`{"ok":true,"changed":true,"pending_effort":"` + in.Effort + `"}`), nil
	case assistantwire.DeviceSessionSend:
		return nil, &rpc.Error{Code: proto.CodeBotBlocked, Message: "refused"}
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

// A message refused after the effort wait failed gives the session its earlier effort back.
func TestEffortIntegRestoresEffortAfterFailedWait(t *testing.T) {
	sess := effortIntegSession("e00004", nil)
	sess.Effort = "medium"
	hub := &effortIntegLateHub{resumeFakeHub: newResumeFakeHub(), session: sess}
	hub.setSessions("box", sess)
	s := effortIntegService(t, hub)

	res, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "e00004", "text": "hi", "effort": "high",
	})
	if err == nil || !strings.Contains(err.Error(), "medium") || !slices.Equal(hub.asked, []string{"high", "medium"}) {
		t.Fatalf("send = %q, err = %v, efforts asked = %v, want high then medium", res, err, hub.asked)
	}
}
