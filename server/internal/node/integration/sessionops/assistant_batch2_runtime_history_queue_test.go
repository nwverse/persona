package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResumeOnlyPersistedRuntimeSessionAwayBeforeConnect(t *testing.T) {
	const sid = "agy-00000000-0000-0000-0000-000000000001"
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(string) {
		saved[sid] = recordtest.Row{
			Launcher:  "agy",
			Cwd:       runtimeHomeDir(),
			StartedAt: time.Now().UTC(),
		}
	})
	n.configure()
	rep := n.call("assistant.send", map[string]any{
		"session_id":  sid,
		"text":        "handover after restart",
		"resume_only": true,
	})
	if rep.code != "runtime_away" {
		t.Fatalf("code=%q reply=%+v, want runtime_away", rep.code, rep)
	}
	if strings.Contains(rep.message, "is gone") {
		t.Fatalf("must not misclassify disconnected runtime session as gone: %+v", rep)
	}
}

func TestResumeOnlyRuntimeSessionAwayBeforeInitialSessionsList(t *testing.T) {
	const sid = "agy-00000000-0000-0000-0000-000000000001"
	var cwd string
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(string) {
		cwd = runtimeHomeDir()
		saved[sid] = recordtest.Row{
			Launcher:  "agy",
			Cwd:       cwd,
			StartedAt: time.Now().UTC(),
		}
	})
	n.configure()
	conn := n.connect(plugin{
		id:    "agy",
		agent: "agy",
		caps:  map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true},
		answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "session.items":
				return nil, &rpc.Error{Code: "not_found", Message: "not indexed yet"}
			case "session.send":
				return map[string]any{"ok": true}, nil
			}
			return nil, nil
		},
	})

	rep := n.call("assistant.send", map[string]any{
		"session_id":   sid,
		"text":         "handover during cold scan",
		"resume_only":  true,
		"origin_known": true,
	})
	if rep.code != "runtime_away" {
		t.Fatalf("before initial runtime.sessions: %+v, want runtime_away", rep)
	}
	if got := len(conn.asked("session.items")); got != 0 {
		t.Fatalf("probed runtime with session.items %d times before initial sessions list; want 0", got)
	}

	conn.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{{
		SessionID: sid, Cwd: cwd, Status: proto.StatusIdle, Launcher: "agy",
	}}})
	n.untilRow("runtime listed session", sid, func(s proto.Session) bool {
		return s.SessionID == sid && s.SourceKind == proto.SourceRuntime && s.Status == proto.StatusIdle
	})

	rep = n.call("assistant.send", map[string]any{
		"session_id":   sid,
		"text":         "handover after initial scan",
		"resume_only":  true,
		"origin_known": true,
	})
	if rep.result == "" {
		t.Fatalf("after initial runtime.sessions: %+v", rep)
	}
	if got := len(conn.asked("session.send")); got != 1 {
		t.Fatalf("session.send calls = %d, want 1", got)
	}
}

func TestRuntimeAssistantQueue(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", map[string]bool{
		"queue_edit":     true,
		"queue_send_now": true,
	}, nil)
	const id = "session-a1"
	b2StartRuntimeAssistant(t, n, rp, id, runtimeHomeDir())
	const child = "queue-child"
	image := proto.Image{Mime: "image/png", Data: "aW1hZ2U="}
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			return map[string]bool{"queued": true}, nil
		case "session.queue.edit":
			return proto.QueueEdit{Queue: []string{"first", ""}, Images: [][]proto.Image{nil, {image}}}, nil
		case "session.queue.send_now":
			return map[string]bool{"sent": true}, nil
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	rp.conn.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: id, Status: proto.StatusWorking, Queued: []string{"first", ""}, Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: []int{0}}},
		{SessionID: child, IsSubagent: true},
	}})
	n.until("runtime queue listed", func() bool {
		rows := listRows(n)
		return len(rows[id].Queued) == 2 && rows[child].Capabilities != nil
	})
	if row := listRows(n)[id]; row.Hierarchy == nil ||
		len(row.Hierarchy.QueuedUnconfirmed) != 1 || row.Hierarchy.QueuedUnconfirmed[0] != 0 || row.TurnError != "" {
		t.Fatalf("runtime review state lost: %+v", row)
	}
	for sid, want := range map[string]bool{id: true, child: false} {
		caps := listRows(n)[sid].Capabilities
		if caps == nil || caps.QueueEdit == nil || caps.QueueSendNow == nil ||
			*caps.QueueEdit != want || *caps.QueueSendNow != want {
			t.Fatalf("queue capabilities for %s: %+v", sid, caps)
		}
	}

	if rep := n.call("session.send", map[string]any{"session_id": id, "text": "next"}); rep.result != `{"ok":true,"queued":true}` {
		t.Fatalf("assistant send: %+v", rep)
	}
	rep := n.call("assistant.send", map[string]any{
		"session_id": id, "text": "supervision", "once_id": "relay-queued", "resume_only": true,
	})
	if rep.result == "" {
		t.Fatalf("assistant.send: %+v", rep)
	}
	var sendReply map[string]any
	if err := json.Unmarshal([]byte(rep.result), &sendReply); err != nil {
		t.Fatal(err)
	}
	if queued, _ := sendReply["queued"].(bool); !queued {
		t.Fatalf("assistant.send dropped queued acceptance: %s", rep.result)
	}

	edit := "session.queue.edit"
	sendNow := "session.queue.send_now"
	rep = n.call(edit, map[string]any{
		"session_id": id, "keep": []int{1},
		"expected_queue": []string{"first", ""}, "expected_unconfirmed": []int{0},
	})
	if rep.result != `{"queue":["first",""],"images":[null,[{"mime":"image/png","data":"aW1hZ2U="}]]}` {
		t.Fatalf("assistant queue edit: %+v", rep)
	}
	if calls := rp.conn.asked(edit); len(calls) != 1 ||
		calls[0] != `{"expected_queue":["first",""],"expected_unconfirmed":[0],"keep":[1],"session_id":"`+id+`"}` {
		t.Fatalf("forwarded edit: %s", calls)
	}
	if rep := n.call(sendNow, map[string]any{"session_id": id}); rep.result != `{"sent":true}` {
		t.Fatalf("assistant send-now: %+v", rep)
	}
	for _, method := range []string{edit, sendNow} {
		rep := n.call(method, map[string]any{"session_id": id + stream.SubagentSep + child})
		if rep.code != "unsupported" || len(rp.conn.asked(method)) != 1 {
			t.Fatalf("%s forwarded to subagent: %+v calls=%s", method, rep, rp.conn.asked(method))
		}
	}
	_ = rp.conn.conn.Close()
	n.untilRow("runtime disconnected", id, func(s proto.Session) bool { return s.SessionID == "" })
	for _, method := range []string{edit, sendNow} {
		rep := n.call(method, map[string]any{"session_id": id})
		if rep.code != "runtime_away" {
			t.Fatalf("%s offline: %+v", method, rep)
		}
	}
}

func TestRuntimeAssistantHistorySurvivesRediscovery(t *testing.T) {
	var home, assistantDir, healthDir, workspace string
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(string) {
		home = os.Getenv("HOME")
		assistantDir = runtimeHomeDir()
		healthDir = filepath.Join(filepath.Dir(assistantDir), "health")
		workspace = filepath.Join(home, "project")
		for id, cwd := range map[string]string{
			"assistant-session": assistantDir,
			"health-session":    healthDir,
			"ordinary-session":  workspace,
		} {
			saved[id] = recordtest.Row{Cwd: cwd, Launcher: "saved-launcher", StartedAt: time.Now()}
		}
	})
	n.configure()

	rows := []proto.Session{}
	for _, id := range []string{"assistant-session", "health-session", "ordinary-session", "external-session"} {
		rows = append(rows, proto.Session{
			SessionID: id, Cwd: home, Launcher: "runtime-launcher", Status: proto.StatusWorking,
			Model: "native-model", PermissionMode: "native-mode", Effort: "high", BypassAvailable: true,
			Compaction: &proto.Compaction{State: "running"},
		})
	}
	publish := func(conn *pluginConn) {
		t.Helper()
		conn.tell("runtime.sessions", map[string]any{"sessions": rows})
		n.until("runtime snapshot", func() bool { return len(listRows(n)) == len(rows) })
	}
	check := func() {
		t.Helper()
		sessions := listRows(n)
		for _, id := range []string{"assistant-session", "health-session", "ordinary-session", "external-session"} {
			s, ok := sessions[id]
			if !ok {
				t.Fatalf("missing runtime session %s", id)
			}
			expectedDir := home
			switch id {
			case "assistant-session":
				expectedDir = assistantDir
			case "health-session":
				expectedDir = healthDir
			}
			if s.Cwd != expectedDir {
				t.Errorf("%s directory %q, want %q", id, s.Cwd, expectedDir)
			}
			owned := id != "external-session"
			if s.StartedByPersona != owned {
				t.Errorf("%s ownership %v, want %v", id, s.StartedByPersona, owned)
			}
			if owned && s.Launcher != "saved-launcher" {
				t.Errorf("%s launcher %q", id, s.Launcher)
			}
			if s.Status != proto.StatusWorking || s.Model != "native-model" ||
				s.PermissionMode != "native-mode" || s.Effort != "high" || !s.BypassAvailable {
				t.Errorf("runtime state changed for %s: %+v", id, s)
			}
			if s.RequestedModel != nil {
				t.Errorf("%s has a Persona-requested model, but the runtime owns its model selection", id)
			}
			if s.Compaction == nil || s.Compaction.State != "running" {
				t.Errorf("runtime compaction changed for %s: %+v", id, s)
			}
			if s.Capabilities == nil || !s.Capabilities.Send ||
				s.Capabilities.Model == nil || !*s.Capabilities.Model {
				t.Errorf("runtime capabilities changed for %s: %+v", id, s.Capabilities)
			}
		}
	}
	connect := func() *pluginConn {
		return n.connect(plugin{
			id:    "dsh",
			agent: "dsh",
			caps: map[string]bool{
				"start": true, "send": true, "interrupt": true, "assistant": true,
				"modes": true, "model": true,
			},
		})
	}
	conn := connect()
	publish(conn)
	check()
	_ = conn.conn.Close()
	n.until("runtime disconnected", func() bool {
		_, ok := listRows(n)["external-session"]
		return !ok
	})
	conn = connect()
	publish(conn)
	check()
}

func TestAgyPrimaryMemoryStartAndSend(t *testing.T) {
	for _, main := range []bool{false, true} {
		for _, off := range []bool{false, true} {
			t.Run("main="+map[bool]string{true: "true", false: "false"}[main]+"/autoOff="+map[bool]string{true: "true", false: "false"}[off], func(t *testing.T) {
				n, rp := assistantRuntime(t, "agy", "agy", map[string]bool{"standing_memory": true}, nil)
				n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
					switch method {
					case "assistant.lark":
						return proto.AssistantLark{PrimaryMemoryWriter: true, AutoMemoryOff: off}, true, nil
					case "assistant.context":
						return map[string]any{"text": "- 现在：测试时间"}, true, nil
					}
					return nil, false, nil
				})
				cwd := runtimeHomeDir()
				rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
					if method == "session.start" {
						return map[string]any{"session": map[string]any{
							"session_id": "agy-a1", "cwd": cwd, "status": "idle",
						}}, nil
					}
					return map[string]any{"ok": true}, nil
				})
				if rep := n.call("assistant.send", map[string]any{
					"launcher": "agy", "cwd": cwd, "text": "hello", "is_main": main,
				}); rep.result == "" {
					t.Fatalf("assistant.send: %+v", rep)
				}
				for _, method := range []string{"session.start", "session.send"} {
					calls := rp.conn.asked(method)
					var req struct {
						Dir     *string `json:"memory_dir"`
						Rules   string  `json:"memory_instructions"`
						Context string
					}
					if len(calls) != 1 || json.Unmarshal([]byte(calls[0]), &req) != nil ||
						req.Dir == nil || (*req.Dir == "") != off {
						t.Fatalf("%s: missing or unexpected memory grant: %s", method, calls)
					}
					for _, want := range []string{"## Memory", "memory_remember", "Never just say"} {
						if !strings.Contains(req.Rules, want) {
							t.Errorf("%s missing %q", method, want)
						}
					}
					if strings.Contains(req.Rules, "frontmatter") == off || (!off && !strings.Contains(req.Rules, *req.Dir)) {
						t.Errorf("%s incorrect index guidance", method)
					}
					if method == "session.send" && strings.Contains(req.Context, "memory_remember") != off {
						t.Error("first-turn fallback must cover only an absent standing directory")
					}
				}
			})
		}
	}
}
