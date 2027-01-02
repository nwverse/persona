//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexRemoteChecklistInSessionList(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	_, remote := connectRemoteFixture(t, n, home, "sample", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	send := func(method, params string) {
		t.Helper()
		fixtureNotice(remote, agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(json.RawMessage(fmt.Sprintf(params, remoteRaw)))})
	}
	row := func() proto.Session {
		t.Helper()
		for _, session := range n.listing().List(t.Context(), false) {
			if session.SessionID == id {
				return session
			}
		}
		t.Fatalf("Codex thread %s missing from session snapshot", id)
		return proto.Session{}
	}
	send("turn/started", `{"threadId":%q,"turn":{"id":"turn-1","status":"inProgress"}}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"inProgress"},{"step":"Add mapping","status":"pending"},{"step":"Run tests","status":"pending"}]}`)
	initial := row()
	if plan := initial.Plan; plan == nil || plan.Done != 0 || plan.Total != 3 || plan.Current != "Inspect parser" {
		t.Fatalf("initial live checklist = %+v", plan)
	}
	at := initial.Plan.At
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"inProgress"},{"step":"Add mapping","status":"pending"},{"step":"Run tests","status":"pending"}]}`)
	if plan := row().Plan; plan == nil || !plan.At.Equal(at) {
		t.Fatalf("duplicate checklist changed progress time: %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"completed"},{"step":"Add mapping","status":"inProgress"},{"step":"Run tests","status":"pending"}]}`)
	advanced := row()
	if plan := advanced.Plan; plan == nil || plan.Done != 1 || plan.Total != 3 || plan.Current != "Add mapping" ||
		listKey([]proto.Session{initial}) == listKey([]proto.Session{advanced}) {
		t.Fatalf("advanced live checklist = %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"older-turn","plan":[]}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":null}`)
	send("item/completed", `{"threadId":%q,"turnId":"turn-1","item":{"id":"proposal","type":"plan","text":"Proposed changes"}}`)
	if plan := row().Plan; plan == nil || plan.Current != "Add mapping" {
		t.Fatalf("unrelated events changed checklist: %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"completed"},{"step":"Add mapping","status":"completed"},{"step":"Run tests","status":"completed"}]}`)
	if plan := row().Plan; plan == nil || plan.Done != 3 || plan.Total != 3 || plan.Current != "" {
		t.Fatalf("completed checklist = %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[]}`)
	if plan := row().Plan; plan != nil {
		t.Fatalf("explicit clear left a checklist: %+v", plan)
	}
	send("turn/completed", `{"threadId":%q,"turn":{"id":"turn-1","status":"completed"}}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[{"step":"Run tests","status":"inProgress"}]}`)
	if plan := row().Plan; plan != nil {
		t.Fatalf("late notification from a closed turn restored the checklist: %+v", plan)
	}
}

func TestCodexRemoteIdentityAndOnlyReadDiscovery(t *testing.T) {
	n := remoteTestNode(t)
	h1, h2 := t.TempDir(), t.TempDir()
	f1, _ := connectRemoteFixture(t, n, h1, "one", remoteRaw, remoteOther)
	f2, _ := connectRemoteFixture(t, n, h2, "two", remoteRaw)
	id1 := n.codexPool.Register(h1, remoteRaw, "")
	id2 := n.codexPool.Register(h2, remoteRaw, "")
	if id1 == id2 || !validID(id1) || !validID(id2) {
		t.Fatalf("identity collision: %s %s", id1, id2)
	}
	if n.codexPool.Register(n.codexHome(), remoteRaw, "") != remoteRaw {
		t.Fatal("legacy identity changed")
	}
	if f1.Count("thread/resume") != 0 || f2.Count("thread/resume") != 0 || f1.Count("turn/start") != 0 {
		t.Fatal("discovery changed runtime")
	}
	if f1.Count("thread/loaded/list") < 2 {
		t.Fatal("loaded pagination skipped")
	}
	sessions := n.codexSessions(map[string]bool{})
	// The legacy routing identity has neither a rollout nor a live owner.
	if len(sessions) != 3 {
		t.Fatalf("sessions: %d", len(sessions))
	}
	if _, _, err := n.codexPool.Owner(id1); err != nil {
		t.Fatal(err)
	}
}

func TestCodexSharedOriginKeepsTheLiveOwnerRoute(t *testing.T) {
	n := remoteTestNode(t)
	home, bus := startFakeCodexBus(t, remoteRaw)
	state := fmt.Sprintf(`{"projectless-thread-ids":[%q]}`, remoteRaw)
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(home, "rollout-"+remoteRaw+".jsonl")
	meta := `{"type":"session_meta","payload":{"originator":"persona","source":"vscode"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	id := n.codexPool.Register(home, remoteRaw, rollout)
	if err := n.sender().Send(context.Background(), id, "App fallback", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-bus.turns:
	default:
		t.Fatal("the App window did not take the fallback send")
	}

	remote, _ := connectRemoteFixture(t, n, home, "shared", remoteRaw)
	if err := n.sender().Send(context.Background(), id, "Live owner", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if remote.Count("turn/start") != 1 {
		t.Fatal("the live owner did not take the send")
	}
	select {
	case <-bus.turns:
		t.Fatal("a send with a live owner went through the App fallback")
	default:
	}

	other, _ := connectRemoteFixture(t, n, home, "other", remoteRaw)
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-y"}); refusalCode(err) != "codex_read_only" {
		t.Fatalf("settings with conflicting owners = %v, want codex_read_only", err)
	}
	if len(bus.settings) != 0 || remote.Count("thread/settings/update") != 0 || other.Count("thread/settings/update") != 0 {
		t.Fatal("settings reached an endpoint despite the owner conflict")
	}
}

func TestCodexRemoteQueuesBeforeSteering(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	if err := n.sender().Send(context.Background(), id, "合成请求", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.Count("thread/resume") != 1 || f.Count("turn/start") != 1 {
		t.Fatal("first message routing")
	}
	f.Responds(func(method string, _ map[string]any) (any, bool) {
		return map[string]any{"queuedSubmission": map[string]any{"id": "accepted"}}, method == "thread/queue/add"
	})
	for i, status := range []string{proto.StatusWorking, proto.StatusBlocked} {
		fixtureStatus(c, remoteRaw, status)
		ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), "message-id"))
		if err := n.sender().Send(ctx, id, "follow up", nil, inputwire.SendOptions{}); err != nil || !*queued {
			t.Fatalf("%s send = %v, queued = %v", status, err, *queued)
		}
		adds := f.Sent("thread/queue/add")
		if len(adds) != i+1 || inputText(adds[i]) != "follow up" || adds[i]["threadId"] != remoteRaw ||
			adds[i]["clientUserMessageId"] != "message-id" || f.Count("turn/steer") != 0 {
			t.Fatalf("%s queue requests = %v", status, adds)
		}
	}
	f.Mu.Lock()
	f.Response = nil // older server rejects the queue method
	f.Reject = "turn/steer"
	f.Mu.Unlock()
	if err := n.sender().Send(t.Context(), id, "blocked", nil, inputwire.SendOptions{Steer: true}); err == nil || f.Count("turn/steer") != 0 {
		t.Fatalf("rejected queue crossed a blocked card: %v", err)
	}
	fixtureStatus(c, remoteRaw, proto.StatusWorking)
	_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": "wait", "steer": false})
	if err == nil || f.Count("thread/queue/add") != 4 || f.Count("turn/steer") != 0 {
		t.Fatalf("explicit Queue fell through to steer: %v", err)
	}
	err = n.sender().Send(context.Background(), id, "合成插话", nil, inputwire.SendOptions{})
	if err == nil || f.Count("thread/queue/add") != 5 || f.Count("turn/start") != 1 || f.Count("turn/steer") != 1 {
		t.Fatalf("steer fallback: %v", err)
	}
	f.Mu.Lock()
	f.RejectMessage = "no active turn to steer"
	f.Mu.Unlock()
	if err := n.codexPool.SendInterjection(t.Context(), id, "an answer"); err == nil || f.Count("thread/queue/add") != 5 || f.Count("turn/start") != 1 || f.Count("turn/steer") != 2 {
		t.Fatalf("an answer went past the turn that asked: %v", err)
	}
	if err := n.codexPool.InterruptSession(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if f.Count("thread/backgroundTerminals/clean") != 0 {
		t.Fatal("stopped external background jobs")
	}
	t0 := c.LoadedThreads()[remoteRaw]
	if !t0.Joined() {
		t.Fatal("not joined")
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	for _, m := range f.Got {
		if m.Method == "thread/resume" {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			if len(p) != 2 {
				t.Fatalf("runtime overrides: %s", m.Params)
			}
		}
	}
}

func TestCodexRemoteOwnerConflictAndStdioRefuse(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f1, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f2, _ := connectRemoteFixture(t, n, home, "two", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	if err := n.sender().Send(context.Background(), id, "不应发送", nil, inputwire.SendOptions{}); err == nil {
		t.Fatal("ambiguous owner accepted")
	}
	if f1.Count("turn/start")+f2.Count("turn/start")+f1.Count("thread/resume")+f2.Count("thread/resume") != 0 {
		t.Fatal("selected an ambiguous owner")
	}
	offline := n.codexPool.Register(t.TempDir(), remoteOther, "")
	for _, method := range []string{"session.send", "session.keys", "session.close", "session.modes", "session.queue.edit", "terminal.watch", "assistant.send", "session.interrupt"} {
		_, err := n.handle(context.Background(), method, json.RawMessage(`{"session_id":"`+offline+`","text":"must not execute"}`))
		if err == nil {
			t.Fatalf("%s accepted for stdio history", method)
		}
	}
	_, err := n.handle(context.Background(), "session.start", json.RawMessage(`{"resume_session_id":"`+offline+`"}`))
	if err == nil {
		t.Fatal("Claude resume accepted")
	}
	if p := n.TranscriptPath("c0de-00000000000000000000000000000000"); p != "" {
		t.Fatal("unknown opaque key fell through")
	}
}

func TestCodexRemoteActiveWriterIsAnUndeliveredConflict(t *testing.T) {
	for _, method := range []string{"thread/resume", "turn/start"} {
		t.Run(method, func(t *testing.T) {
			n := remoteTestNode(t)
			home := t.TempDir()
			owner, _ := connectRemoteFixture(t, n, home, "owner", remoteRaw)
			other, _ := connectRemoteFixture(t, n, home, "other")
			id := n.codexPool.Register(home, remoteRaw, "")
			owner.Mu.Lock()
			owner.Reject = method
			owner.RejectMessage = "thread " + remoteRaw + " already has an active writer"
			owner.Mu.Unlock()

			err := n.sender().Send(context.Background(), id, "follow up once", nil, inputwire.SendOptions{})
			code, data := refusalOf(t, err)
			if code != "codex_writer_busy" || data["delivered"] != "none" {
				t.Fatalf("active writer refusal = %s %v (%v)", code, data, err)
			}
			if !strings.Contains(err.Error(), "原 Codex") || !strings.Contains(fmt.Sprint(data["detail"]), "active writer") {
				t.Fatalf("conflict does not explain recovery and retain its diagnostic: %v %v", err, data)
			}
			wantStarts := 1
			if method == "thread/resume" {
				wantStarts = 0
			}
			if owner.Count(method) != 1 || owner.Count("turn/start") != wantStarts {
				t.Fatalf("owning writer calls: resume=%d start=%d", owner.Count("thread/resume"), owner.Count("turn/start"))
			}
			if other.Count("thread/resume")+other.Count("turn/start") != 0 {
				t.Fatal("active writer fell back to a competing app-server")
			}
		})
	}
}

func TestCodexRemoteUnknownDeliveryNoRetry(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	f.Mu.Lock()
	f.Drop = "turn/start"
	f.Mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := n.execution().Deliveries().Once("message-one", func() error { return n.sender().Send(ctx, id, "合成请求", nil, inputwire.SendOptions{}) })
	var outcome struct {
		Delivered string `json:"delivered"`
	}
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("expected timeout: %v", err)
	}
	_ = json.Unmarshal(errorData(err), &outcome)
	if outcome.Delivered != "unknown" {
		t.Fatalf("unsafe delivery classification: %v", err)
	}
	retry := n.execution().Deliveries().Once("message-one", func() error { t.Fatal("repeated delivery"); return nil })
	if retry == nil || f.Count("turn/start") != 1 {
		t.Fatalf("retry: %v", retry)
	}
}
func errorData(err error) []byte {
	if e, ok := err.(*rpc.Error); ok {
		return e.Data
	}
	return nil
}

func TestCodexRemoteApprovalsOnlyExplicitAndResolvedNoReply(t *testing.T) {
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	blocker := make(chan struct{})
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { <-blocker; yes := true; return proto.Resolution{Allow: &yes} }
	fh.mu.Unlock()
	defer close(blocker)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	if err := n.codexPool.Attach(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.Push(map[string]any{"id": 7, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": remoteRaw, "itemId": "x", "command": "printf synthetic"}})
	waitFor(t, "phone approval", func() bool { return len(fh.interactions()) == 1 })
	f.Push(map[string]any{"method": "serverRequest/resolved", "params": map[string]any{"threadId": remoteRaw, "requestId": 7}})
	waitFor(t, "approval withdrawn", func() bool { return !c.HasThreadAsk(remoteRaw) })
	f.Push(map[string]any{"id": 8, "method": "item/tool/call", "params": map[string]any{"threadId": remoteRaw}})
	time.Sleep(80 * time.Millisecond)
	if f.ReplyCount() != 0 {
		t.Fatal("observer answered without a live user decision")
	}
}

func TestCodexRemoteChildApprovalRequiresSupervisorDecision(t *testing.T) {
	const command = "item/commandExecution/requestApproval"
	const edit = "item/fileChange/requestApproval"
	for _, tc := range []struct {
		name, method, parent, answeredBy string
		rollout, marked, allow, always   bool
		wantParent                       bool
		decision                         string
	}{
		{name: "command", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, wantParent: true, decision: "accept"},
		{name: "file-change", method: edit, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, wantParent: true, decision: "decline"},
		{name: "rollout-parent", method: command, parent: "parent-managed", answeredBy: proto.AnsweredByAssistant,
			rollout: true, marked: true, allow: true, wantParent: true, decision: "accept"},
		{name: "unmarked", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant, allow: true, wantParent: true},
		{name: "standalone", method: command, answeredBy: proto.AnsweredByAssistant, marked: true, allow: true, decision: "accept"},
		{name: "standalone-deny", method: edit, answeredBy: proto.AnsweredByAssistant, marked: true, decision: "decline"},
		{name: "owner-file-allow", method: edit, allow: true, decision: "accept"},
		{name: "owner-file-deny", method: edit, decision: "decline"},
		{name: "parent-unknown", method: command, parent: "parent-managed", answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, decision: "accept"},
		{name: "self-parent", method: command, parent: remoteRaw, answeredBy: proto.AnsweredByAssistant, marked: true, allow: true, decision: "accept"},
		{name: "terminal-actor", method: command, parent: remoteOther, answeredBy: proto.AnsweredByTerminal,
			marked: true, allow: true, wantParent: true},
		{name: "no-standing-grant", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, always: true, wantParent: true},
		{name: "extra-permissions", method: "item/permissions/requestApproval", parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			hub := withFakeHub(t, n)
			home := t.TempDir()
			if tc.rollout {
				payload := fmt.Sprintf(`{"id":%q,"source":{"subagent":{"thread_spawn":{"parent_thread_id":%q}}}}`, remoteRaw, remoteOther)
				writeMetaRollout(t, home, remoteRaw, payload, time.Now())
			}
			f, remote := connectRemoteFixture(t, n, home, "one", remoteRaw)
			childID := n.codexPool.Register(home, remoteRaw, "")
			parentID := n.codexPool.Register(home, remoteOther, "")
			otherHomeParent := n.codexPool.Register(n.codexHome(), remoteOther, "")
			if childID == "" || parentID == "" || parentID == otherHomeParent {
				t.Fatalf("unusable fixture identities: child %q, same-home parent %q, other-home parent %q", childID, parentID, otherHomeParent)
			}
			f.Responds(func(method string, p map[string]any) (any, bool) {
				return map[string]any{"thread": map[string]any{"id": remoteRaw, "cwd": home, "parentThreadId": tc.parent}}, method == "thread/read"
			})
			if err := fixtureRefresh(remote); err != nil {
				t.Fatal(err)
			}
			if err := remote.Join(t.Context(), childID, false); err != nil {
				t.Fatal(err)
			}
			if tc.parent == "parent-managed" {
				rows := n.codexSessions(map[string]bool{})
				at := slices.IndexFunc(rows, func(row proto.Session) bool { return row.SessionID == childID })
				if at < 0 || !rows[at].IsSubagent {
					t.Fatal("app-server did not publish the managed child")
				}
				wantThread, wantSession := "", ""
				if tc.rollout {
					wantThread, wantSession = remoteOther, parentID
				}
				if row := rows[at]; row.ParentThreadID != wantThread || row.ParentSessionID != wantSession {
					t.Fatalf("child parent = (%q, %q), want (%q, %q)", row.ParentThreadID, row.ParentSessionID, wantThread, wantSession)
				}
			}
			observed := make(chan [2]string, 1)
			hub.mu.Lock()
			hub.onApproval = func(ix proto.Interaction, parent string) any {
				observed <- [2]string{ix.SessionID, parent}
				return struct {
					proto.Resolution
					SupervisorDecision bool `json:"supervisor_decision,omitempty"`
				}{proto.Resolution{Allow: &tc.allow, AnsweredBy: tc.answeredBy, Always: tc.always}, tc.marked}
			}
			hub.mu.Unlock()
			params := map[string]any{"threadId": remoteRaw, "itemId": "change-1", "command": "printf synthetic"}
			f.Push(map[string]any{"id": 71, "method": tc.method, "params": params})
			wantParent := ""
			if tc.wantParent {
				wantParent = parentID
			}
			select {
			case got := <-observed:
				if got != [2]string{childID, wantParent} {
					t.Fatalf("approval source = %q, want child %q and parent %q", got, childID, wantParent)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("manager did not receive the approval")
			}
			waitFor(t, "observer finishes processing the manager response", func() bool { return !remote.HasThreadAsk(remoteRaw) })
			if tc.decision == "" {
				if f.ReplyCount() != 0 {
					t.Fatal("observer answered without a valid owner or supervisor decision")
				}
				return
			}
			waitFor(t, "app-server receives the decision", func() bool { return f.ReplyCount() == 1 })
			f.Mu.Lock()
			result := f.Replies[0]
			f.Mu.Unlock()
			var replied struct{ Decision string }
			if err := json.Unmarshal(result.Result, &replied); err != nil || string(result.ID) != "71" || replied.Decision != tc.decision {
				t.Fatalf("app-server reply = (%s, %s), want (71, %s)", result.ID, result.Result, tc.decision)
			}
		})
	}
}
