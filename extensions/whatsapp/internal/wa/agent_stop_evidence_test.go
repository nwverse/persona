package wa

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentStopMissingEvidence(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			dir := t.TempDir()
			conn, be, fh, _, now := setupAgentTest(t, regCfg(), dir)
			run := regStartOne(t, conn, fh, *now)
			sibling := *run
			sibling.MessageID, sibling.State, sibling.StopPending = "earlier", "stopped", true
			other := sibling
			other.MessageID, other.MachineID = "other", "another-machine"
			conn.agent.runs = append(conn.agent.runs, &sibling, &other)
			*now = now.Add(time.Second)

			var stops, reads, interrupts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/assistant/conversations/" + run.SessionID + "/stop":
					stops.Add(1)
					conn.agent.mu.Lock()
					suppressed := !run.takesReplies() && run.StopPending && sibling.StopPending
					conn.agent.mu.Unlock()
					if !suppressed {
						t.Error("local suppression and pending flags must precede the Hub call")
					}
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"code":"not_found"}`)
				case "GET /api/v1/sessions":
					reads.Add(1)
					q := r.URL.Query()
					if q.Get("machine_id") != run.MachineID || q.Get("session_id") != run.SessionID || len(q) != 2 {
						t.Errorf("unexpected lookup %v", q)
					}
					w.WriteHeader(status)
					fmt.Fprint(w, `{"sessions":[],"total":0,"has_more":false,"remove":[]}`)
				default:
					if strings.HasSuffix(r.URL.Path, "/interrupt") {
						interrupts.Add(1)
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			conn.agent.hub = newHubAPI(srv.URL, "synthetic")
			stop := regOwnMsg("STOP1", regFriend, "/stop", *now)
			deliverLive(conn, stop, Chat{Kind: "dm"})
			deliverLive(conn, stop, Chat{Kind: "dm"})
			conn.agent.sweep(t.Context(), *now)
			if _, err := conn.agent.toolAgentReply(t.Context(), json.RawMessage(`{"text":"late","request":"REQ1"}`)); err == nil {
				t.Error("stopped request accepted a reply")
			}
			ended := len(be.sentTexts) > 0 && strings.Contains(be.sentTexts[0].text, "已经结束")
			retry := len(be.sentTexts) == 1 && strings.Contains(be.sentTexts[0].text, "/stop") && !ended
			t.Logf("lookup=%d stops=%d reads=%d interrupts=%d state=%s pending=%v sibling=%v ended=%v retry=%v", status, stops.Load(), reads.Load(), interrupts.Load(), run.State, run.StopPending, sibling.StopPending, ended, retry)
			if stops.Load() != 1 || reads.Load() != 1 || interrupts.Load() != 0 || run.State != "stopped" || !run.StopPending || !sibling.StopPending || !other.StopPending || !retry {
				t.Fatalf("unconfirmed stop lost retry or sent an unexpected message: %+v", be.sentTexts)
			}

			restarted, out, recovered, _, clock := setupAgentTest(t, regCfg(), dir)
			*clock = now.Add(time.Second)
			deliverLive(restarted, stop, Chat{Kind: "dm"})
			if len(out.sentTexts) != 0 || recovered.countPath(http.MethodPost, "/stop") != 0 {
				t.Fatal("replayed stop was handled twice")
			}
			next := regOwnMsg("STOP2", regFriend, "/stop", *clock)
			next.ReplyToID = run.MessageID
			deliverLive(restarted, next, Chat{Kind: "dm"})
			if len(restarted.agent.runs) != 3 || len(out.sentTexts) != 1 || recovered.countPath(http.MethodPost, "/stop") != 1 {
				t.Fatal("expected one successful retry after restart")
			}
			for _, r := range restarted.agent.runs {
				if r.State != "stopped" || r.StopPending != (r.MachineID == other.MachineID) {
					t.Errorf("wrong state for %s: %s pending=%v", r.MessageID, r.State, r.StopPending)
				}
			}
		})
	}
}

// A stop suppresses replies across the shared session, but retry eligibility
// belongs to the chat that requested it. Only confirmation can shrink that set.
func TestAgentStopSiblingRetryModel(t *testing.T) {
	for _, sameMachine := range []bool{false, true} {
		for _, pending := range []bool{false, true} {
			t.Run(fmt.Sprintf("sameMachine=%t/pending=%t", sameMachine, pending), func(t *testing.T) {
				conn, _, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
				target := regStartOne(t, conn, fh, *now)
				target.MainSession = true
				sibling := *target
				sibling.ChatJID, sibling.MessageID, sibling.State = regOther, "earlier", "replied"
				if !sameMachine {
					sibling.MachineID = "another-machine"
				}
				if pending {
					sibling.State, sibling.StopPending = "stopped", true
				}
				conn.agent.runs = append(conn.agent.runs, &sibling)

				for _, confirmed := range []bool{false, true} {
					fh.mu.Lock()
					fh.stopStatus, fh.stopResp = http.StatusNotFound, nil
					if confirmed {
						fh.stopStatus, fh.stopResp = http.StatusOK, map[string]any{"conversation": true}
					}
					fh.mu.Unlock()
					*now = now.Add(time.Second)
					stop := regOwnMsg(fmt.Sprintf("STOP-%t", confirmed), regFriend, "/stop", *now)
					deliverLive(conn, stop, Chat{Kind: "dm"})
					conn.agent.mu.Lock()
					retry := conn.agent.stopTargetLocked(regOther, Message{})
					conn.agent.mu.Unlock()
					wantRetry := pending && !(sameMachine && confirmed)
					wantSuppressed := pending || sameMachine
					if target.State != "stopped" || target.StopPending == confirmed ||
						sibling.StopPending != wantRetry || (retry == &sibling) != wantRetry ||
						sibling.takesReplies() == wantSuppressed {
						t.Fatalf("confirmed=%t: target pending=%t, sibling state=%s pending=%t retry=%t",
							confirmed, target.StopPending, sibling.State, sibling.StopPending, retry != nil)
					}
				}
			})
		}
	}
}

func TestAgentStopNoFallbackOnUnrelatedResponses(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   map[string]any
	}{
		{http.StatusOK, map[string]any{}},
		{http.StatusForbidden, map[string]any{"code": "bot_blocked"}},
		{http.StatusNotFound, map[string]any{"code": "session_hidden"}},
		{http.StatusGatewayTimeout, map[string]any{"error": "timeout"}},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			fh := newFakeHub(t)
			fh.mu.Lock()
			fh.stopStatus, fh.stopResp = tc.status, tc.body
			fh.mu.Unlock()
			a := &agentRunner{hub: fh.api()}
			// A substring in the path is not a 404 response.
			res, err := a.stopAtHub(t.Context(), "m", "s404")
			if err == nil || res.Already || res.Conversation || fh.countPath(http.MethodGet, "/sessions") != 0 || fh.countPath(http.MethodPost, "/interrupt") != 0 {
				t.Fatalf("unexpected fallback or confirmation: %+v, error %v", res, err)
			}
		})
	}
}

func TestAgentStopFallbackEvidence(t *testing.T) {
	const working = `{"machine_id":"m","session_id":"s","status":"working"}`
	const settled = `{"ok":true,"settled":true}`
	for _, tc := range []struct {
		name, rows, interrupt    string
		wantStopped, wantAlready bool
	}{
		{"wrong machine", `{"machine_id":"other","session_id":"s","status":"working"}`, "", false, false},
		{"wrong session", `{"machine_id":"m","session_id":"other","starting":true}`, "", false, false},
		{"old list", working + "," + working, "", false, false},
		{"unknown", `{"machine_id":"m","session_id":"s","status":"unknown"}`, "", false, false},
		{"blocked", `{"machine_id":"m","session_id":"s","status":"blocked"}`, "", false, false},
		{"hidden", `{"machine_id":"m","session_id":"s","session_hidden":true,"status":"working"}`, "", false, false},
		{"idle", `{"machine_id":"m","session_id":"s","status":"idle"}`, "", false, false},
		{"done snapshot", `{"machine_id":"m","session_id":"s","status":"done"}`, "", false, false},
		{"working", working, settled, true, false},
		{"starting", `{"machine_id":"m","session_id":"s","starting":true}`, settled, true, false},
		{"already ended", working, `{"ok":true,"settled":true,"not_running":true}`, false, true},
		{"requested", working, `{"ok":true}`, false, false},
		{"cancelling", working, `{"ok":true,"state":"cancelling"}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var interrupts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/assistant/conversations/s/stop":
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"error":"not a reporting conversation"}`)
				case "GET /api/v1/sessions":
					fmt.Fprintf(w, `{"sessions":[%s]}`, tc.rows)
				case "POST /api/v1/sessions/m/s/interrupt":
					interrupts.Add(1)
					fmt.Fprint(w, tc.interrupt)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			a := &agentRunner{hub: newHubAPI(srv.URL, "synthetic")}
			res, err := a.stopAtHub(t.Context(), "m", "s")
			if (err == nil) != (tc.wantStopped || tc.wantAlready) || res.Conversation != tc.wantStopped || res.Already != tc.wantAlready {
				t.Errorf("stop result %+v, error %v", res, err)
			}
			if n := interrupts.Load(); n > 1 || (n == 1) != (tc.interrupt != "") {
				t.Errorf("unexpected interrupt count %d", n)
			}
		})
	}
}

// A Hub without sessions_lookup can ignore session_id and return an ordinary
// page. Only a unique active match on that page can receive an interrupt.
func TestAgentStopLegacyPage(t *testing.T) {
	const (
		active       = `{"machine_id":"m","session_id":"s","status":"working","title":"same"}`
		starting     = `{"machine_id":"m","session_id":"s","status":"idle","starting":true}`
		otherMachine = `{"machine_id":"other","session_id":"s","status":"working","title":"same"}`
		otherSession = `{"machine_id":"m","session_id":"s2","status":"working","title":"same"}`
		idle         = `{"machine_id":"m","session_id":"s","status":"idle"}`
		hidden       = `{"machine_id":"m","session_id":"s","status":"working","hidden_by_directory":true}`
		archived     = `{"machine_id":"m","session_id":"s","status":"working","archived":true}`
		blocked      = `{"machine_id":"m","session_id":"s","status":"blocked"}`
		stale        = `{"machine_id":"m","session_id":"s","status":"working","state":"offline","updated_at":"2000-01-01T00:00:00Z"}`
		unknown      = `{"machine_id":"m","session_id":"s","status":"unknown","starting":true}`
		resumed      = `{"machine_id":"m","session_id":"s","status":"working","updated_at":"2000-01-01T00:00:00Z"}`
	)
	for _, tc := range []struct {
		name                     string
		rows                     []string
		more, interrupt, settled bool
	}{
		{"target after unrelated rows", []string{otherMachine, otherSession, active}, false, true, true},
		{"target before unrelated rows", []string{starting, otherSession, otherMachine}, true, true, true},
		{"partial page with one row", []string{active}, true, true, true},
		{"resumed with retained update time", []string{resumed}, false, true, true},
		{"retained time without settlement", []string{otherMachine, resumed}, true, true, false},
		{"accepted only", []string{otherMachine, active}, true, true, false},
		{"target outside page", []string{otherMachine, otherSession}, true, false, false},
		{"duplicate conflicting target", []string{active, idle}, true, false, false},
		{"inactive target", []string{otherSession, idle}, false, false, false},
		{"hidden target", []string{otherSession, hidden}, true, false, false},
		{"archived target", []string{otherSession, archived}, false, false, false},
		{"blocked target", []string{otherSession, blocked}, false, false, false},
		{"stale target", []string{otherSession, stale}, false, false, false},
		{"unknown target", []string{otherSession, unknown}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
			run := regStartOne(t, conn, fh, *now)
			run.MachineID, run.SessionID = "m", "s"
			var stops, reads, interrupts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/assistant/conversations/s/stop":
					stops.Add(1)
					conn.agent.mu.Lock()
					suppressed := !run.takesReplies() && run.StopPending
					conn.agent.mu.Unlock()
					if !suppressed {
						t.Error("local stop must precede the Hub call")
					}
					w.WriteHeader(http.StatusNotFound)
				case "GET /api/v1/sessions":
					reads.Add(1)
					total := len(tc.rows)
					if tc.more {
						total += 50
					}
					fmt.Fprintf(w, `{"sessions":[%s],"total":%d,"has_more":%t}`, strings.Join(tc.rows, ","), total, tc.more)
				case "POST /api/v1/sessions/m/s/interrupt":
					interrupts.Add(1)
					fmt.Fprintf(w, `{"ok":true,"settled":%t}`, tc.settled)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			conn.agent.hub = newHubAPI(srv.URL, "synthetic")
			stop := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
			deliverLive(conn, stop, Chat{Kind: "dm"})
			deliverLive(conn, stop, Chat{Kind: "dm"})
			if n := interrupts.Load(); stops.Load() != 1 || reads.Load() != 1 || n > 1 || (n == 1) != tc.interrupt {
				t.Errorf("stops=%d reads=%d interrupts=%d", stops.Load(), reads.Load(), n)
			}
			if run.State != "stopped" || run.StopPending == tc.settled || len(be.sentTexts) != 1 {
				t.Fatalf("state=%s pending=%t notices=%d", run.State, run.StopPending, len(be.sentTexts))
			}
			text := be.sentTexts[0].text
			if strings.Contains(text, "已经结束") || strings.Contains(text, "/stop") == tc.settled {
				t.Errorf("unexpected stop notice %q", text)
			}
		})
	}
}

func TestAgentStopEmptyLookupAfterLateStart(t *testing.T) {
	conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
	if !conn.agent.claim(regFriend, regOwnMsg("REQ1", regFriend, "/agent test", *now), "dm", *now) {
		t.Fatal("failed to claim request")
	}
	run := conn.agent.runs[0]
	deliverLive(conn, regOwnMsg("STOP1", regFriend, "/stop", *now), Chat{Kind: "dm"})
	if run.State != "stopped" || len(be.sentTexts) != 1 || fh.countPath(http.MethodPost, "/stop") != 0 {
		t.Fatal("expected local stop before startup completes")
	}
	fh.mu.Lock()
	fh.stopStatus = http.StatusNotFound
	fh.mu.Unlock()
	conn.agent.finishStart(t.Context(), run, "", agentStarted{machineID: "m", sessionID: "s"}, nil, nil)
	if run.State != "stopped" || !run.StopPending || len(be.sentTexts) != 2 || !strings.Contains(be.sentTexts[1].text, "/stop") || fh.countPath(http.MethodGet, "/sessions") != 1 {
		t.Fatalf("late start lost pending stop: state=%s pending=%v notices=%+v", run.State, run.StopPending, be.sentTexts)
	}
	fh.mu.Lock()
	fh.stopStatus, fh.stopResp = http.StatusOK, map[string]any{"already": true}
	fh.mu.Unlock()
	deliverLive(conn, regOwnMsg("STOP2", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"})
	if run.State != "stopped" || run.StopPending || len(be.sentTexts) != 3 || !strings.Contains(be.sentTexts[2].text, "已经结束") || fh.countPath(http.MethodPost, "/stop") != 2 {
		t.Fatal("explicit completion on retry did not settle the late stop")
	}
}

func TestAgentStopAppReportMatchesMachine(t *testing.T) {
	conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
	open := regStartOne(t, conn, fh, *now)
	pending := *open
	pending.MessageID, pending.MachineID = "earlier", "another-machine"
	pending.State, pending.StopPending = "stopped", true
	conn.agent.runs = append(conn.agent.runs, &pending)
	fh.mu.Lock()
	fh.reporters = []map[string]any{{"session_id": open.SessionID, "stopped_by": "app", "stopped_at": now.Add(time.Second)}}
	fh.mu.Unlock()
	conn.agent.stoppedInApp(t.Context())
	if !open.isOpen() || !pending.StopPending || len(be.sentTexts) != 0 {
		t.Fatal("ambiguous app report settled a stop")
	}
	fh.mu.Lock()
	fh.reporters = []map[string]any{{"machine_id": open.MachineID, "session_id": open.SessionID, "stopped_by": "app", "stopped_at": now.Add(time.Second)}}
	fh.mu.Unlock()
	conn.agent.stoppedInApp(t.Context())
	if open.State != "stopped" || !pending.StopPending || len(be.sentTexts) != 1 {
		t.Fatal("app report did not stop just the matching machine")
	}
}
