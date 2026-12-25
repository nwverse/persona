package wa

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAgentStopFailureAllowsRetryQuotedUnquotedAndAfterRestart(t *testing.T) {
	t.Run("unquoted retry after hub failure stops background work", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		fh.mu.Lock()
		fh.stopStatus = http.StatusInternalServerError
		fh.stopResp = map[string]any{"error": "hub temporarily unavailable"}
		fh.mu.Unlock()

		deliverLive(conn, regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 1 {
			t.Fatalf("expected 1 stop call, got %d", fh.countPath(http.MethodPost, "/stop"))
		}
		if run.State == "stopped" {
			t.Fatalf("run must not be marked stopped when stopAtHub failed (state=%s)", run.State)
		}
		if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "重试") {
			t.Fatalf("expected visible stop-failure notice asking to retry, got %+v", be.sentTexts)
		}

		// Hub recovers: unquoted /stop must retry and confirm stop.
		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []map[string]any{{"title": "后台分析"}}}
		fh.mu.Unlock()

		deliverLive(conn, regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Second)), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("expected unquoted /stop retry to call hub /stop again, got %d calls", fh.countPath(http.MethodPost, "/stop"))
		}
		if run.State != "stopped" {
			t.Fatalf("expected run state=stopped after confirmed stop, got %s", run.State)
		}
		if len(be.sentTexts) != 2 || !strings.Contains(be.sentTexts[1].text, "已停止") || !strings.Contains(be.sentTexts[1].text, "后台分析") {
			t.Fatalf("expected confirmed stop summary on retry, got %+v", be.sentTexts)
		}
	})

	t.Run("quoted retry after hub timeout then idempotent third stop", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		fh.mu.Lock()
		fh.stopStatus = http.StatusGatewayTimeout
		fh.stopResp = map[string]any{"error": "gateway timeout"}
		fh.mu.Unlock()

		s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
		s1.ReplyToID = "REQ1"
		deliverLive(conn, s1, Chat{Kind: "dm"})
		if run.State == "stopped" {
			t.Fatalf("run must not be marked stopped after timeout")
		}

		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
		fh.mu.Unlock()

		s2 := regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Second))
		s2.ReplyToID = "REQ1"
		deliverLive(conn, s2, Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 || run.State != "stopped" {
			t.Fatalf("quoted retry did not stop run: calls=%d state=%s", fh.countPath(http.MethodPost, "/stop"), run.State)
		}
		if len(be.sentTexts) < 2 || !strings.Contains(be.sentTexts[1].text, "已停止") {
			t.Fatalf("expected confirmed stop reply, got %+v", be.sentTexts)
		}

		// Once confirmed stopped, a subsequent quoted /stop reports already stopped without calling Hub again.
		s3 := regOwnMsg("STOP3", regFriend, "/stop", now.Add(3*time.Second))
		s3.ReplyToID = "REQ1"
		deliverLive(conn, s3, Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("confirmed stopped run should not call hub /stop again, got %d", fh.countPath(http.MethodPost, "/stop"))
		}
		if len(be.sentTexts) != 3 || !strings.Contains(be.sentTexts[2].text, "已经停止了") {
			t.Fatalf("expected already-stopped reply on third /stop, got %+v", be.sentTexts)
		}
	})

	for _, quoted := range []bool{false, true} {
		name := "unquoted_after_restart"
		if quoted {
			name = "quoted_after_restart"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			conn, _, fh, _, now := setupAgentTest(t, regCfg(), dir)
			regStartOne(t, conn, fh, *now)

			fh.mu.Lock()
			fh.stopStatus = http.StatusServiceUnavailable
			fh.stopResp = map[string]any{"error": "unavailable"}
			fh.mu.Unlock()

			s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
			if quoted {
				s1.ReplyToID = "REQ1"
			}
			deliverLive(conn, s1, Chat{Kind: "dm"})
			if fh.countPath(http.MethodPost, "/stop") != 1 {
				t.Fatalf("setup: expected 1 stop attempt, got %d", fh.countPath(http.MethodPost, "/stop"))
			}

			// Restart extension from persisted agent-state.json after Hub recovers.
			fh.mu.Lock()
			fh.stopStatus = http.StatusOK
			fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
			fh.mu.Unlock()

			conn2, be2, _, _, now2 := setupAgentTest(t, regCfg(), dir)
			conn2.agent.hub = fh.api()
			*now2 = now.Add(5 * time.Second)

			s2 := regOwnMsg("STOP2", regFriend, "/stop", *now2)
			if quoted {
				s2.ReplyToID = "REQ1"
			}
			deliverLive(conn2, s2, Chat{Kind: "dm"})
			if fh.countPath(http.MethodPost, "/stop") != 2 {
				t.Fatalf("after restart, /stop (quoted=%v) did not retry hub /stop: calls=%d", quoted, fh.countPath(http.MethodPost, "/stop"))
			}
			if len(conn2.agent.runs) != 1 || conn2.agent.runs[0].State != "stopped" {
				t.Fatalf("after restart, expected run stopped, got %+v", conn2.agent.runs)
			}
			if len(be2.sentTexts) != 1 || !strings.Contains(be2.sentTexts[0].text, "已停止") {
				t.Fatalf("expected confirmed stop reply after restart, got %+v", be2.sentTexts)
			}
		})
	}

	t.Run("replied run failed stop can still be retried unquoted after restart", func(t *testing.T) {
		dir := t.TempDir()
		conn, _, fh, _, now := setupAgentTest(t, regCfg(), dir)
		regStartOne(t, conn, fh, *now)
		if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"先回一句","request":"REQ1"}`)); err != nil {
			t.Fatal(err)
		}

		fh.mu.Lock()
		fh.stopStatus = http.StatusInternalServerError
		fh.stopResp = map[string]any{"error": "boom"}
		fh.mu.Unlock()

		s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
		s1.ReplyToID = "REQ1"
		deliverLive(conn, s1, Chat{Kind: "dm"})

		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
		fh.mu.Unlock()

		conn2, be2, _, _, now2 := setupAgentTest(t, regCfg(), dir)
		conn2.agent.hub = fh.api()
		*now2 = now.Add(5 * time.Second)
		deliverLive(conn2, regOwnMsg("STOP2", regFriend, "/stop", *now2), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("expected unquoted /stop after restart to retry stop for replied run, got %d calls", fh.countPath(http.MethodPost, "/stop"))
		}
		if len(be2.sentTexts) != 1 || !strings.Contains(be2.sentTexts[0].text, "已停止") {
			t.Fatalf("expected confirmed stop reply, got %+v", be2.sentTexts)
		}
	})
}

func TestAgentAccountChangeAndLogoutInvalidateInFlightWork(t *testing.T) {
	const accountB = "12025550299@s.whatsapp.net"
	const accountBLID = "22220002@lid"

	t.Run("in-flight runChat never sends to old chat after account switch", func(t *testing.T) {
		cfg := regCfg()
		cfg.AgentLaunchers = []string{"codex"}
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())

		started := make(chan struct{})
		release := make(chan struct{})
		fh.mu.Lock()
		fh.onStart = func(_ map[string]any) (int, map[string]any) {
			close(started)
			<-release
			// Return a different launcher so finishStart would post a launcher-mismatch note if not invalidated.
			return http.StatusOK, map[string]any{
				"session": map[string]any{
					"machine_id": "mac-default",
					"session_id": "sess_old_a",
					"launcher":   "claude",
				},
			}
		}
		fh.mu.Unlock()

		conn.callbacks().OnMessage(regOwnMsg("REQ_A", regFriend, "/agent codex secret task", *now), Chat{Kind: "dm"}, true)
		<-started

		// Account switches to Account B while runChat is in flight.
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)
		close(release)
		conn.agent.Wait()

		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("old account runChat sent message through new account: %+v", sent)
		}
	})

	t.Run("in-flight sweep never sends old answer after account switch", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		inItems := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items") {
				once.Do(func() { close(inItems) })
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."},{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Account A private answer"}]}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
		}
		fh.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			conn.agent.sweep(context.Background(), now.Add(time.Minute))
		}()

		<-inItems
		// Switch to Account B while sweep holds the old Account A run slice.
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)
		close(release)
		<-done

		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("old account sweep sent answer through new account: %+v", sent)
		}
	})

	t.Run("in-flight stop never sends reply or edits live progress after logout and new account login", func(t *testing.T) {
		cfg := regCfg()
		cfg.AgentLiveProgress = agentLiveProgressAll
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		// Create a live progress bubble on Account A first.
		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"working","state":"working"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(20*time.Second))
		be.mu.Lock()
		beforeSends := len(be.sentTexts)
		beforeEdits := len(be.sentEdits)
		be.mu.Unlock()
		if beforeSends != 1 {
			t.Fatalf("setup: expected live progress bubble, got %d sends", beforeSends)
		}

		inStop := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
				once.Do(func() { close(inStop) })
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"conversation":true,"tasks":[]}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		conn.callbacks().OnMessage(regOwnMsg("STOP_A", regFriend, "/stop", now.Add(25*time.Second)), Chat{Kind: "dm"}, true)
		<-inStop

		// Account A logs out via Conn.Logout, then Account B connects while stop is still in flight.
		if err := conn.Logout(context.Background()); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		be.mu.Lock()
		be.connected = true
		be.jid = accountB
		be.lid = accountBLID
		be.mu.Unlock()
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)

		close(release)
		conn.agent.Wait()

		be.mu.Lock()
		afterSends := len(be.sentTexts)
		afterEdits := len(be.sentEdits)
		be.mu.Unlock()
		if afterSends != beforeSends || afterEdits != beforeEdits {
			t.Fatalf("old account stop leaked send/edit through new account: sends %d->%d edits %d->%d",
				beforeSends, afterSends, beforeEdits, afterEdits)
		}
	})

	t.Run("direct postReplyOpts on invalidated run refuses to send", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)
		conn.callbacks().OnLoggedOut("unpaired")
		be.mu.Lock()
		be.connected = true
		be.mu.Unlock()
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)

		err := conn.agent.postReplyOpts(context.Background(), run, "stale reply", true, true, "replied", "", nil)
		if err == nil {
			t.Fatal("expected error when posting reply for invalidated old-account run")
		}
		be.mu.Lock()
		sent := len(be.sentTexts)
		be.mu.Unlock()
		if sent != 0 {
			t.Fatalf("invalidated run sent %d messages through new account", sent)
		}
	})
}
