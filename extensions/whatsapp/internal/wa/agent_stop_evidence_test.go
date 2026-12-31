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
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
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
			retry := len(be.sentTexts) == 1 && strings.Contains(be.sentTexts[0].text, "/stop") && !strings.Contains(be.sentTexts[0].text, "已经结束")
			t.Logf("lookup=%d stops=%d reads=%d interrupts=%d state=%s pending=%v sibling=%v retry=%v", status, stops.Load(), reads.Load(), interrupts.Load(), run.State, run.StopPending, sibling.StopPending, retry)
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
	fh.stopStatus = http.StatusNotFound
	conn.agent.finishStart(t.Context(), run, "", agentStarted{machineID: "m", sessionID: "s"}, nil, nil)
	if run.State != "stopped" || !run.StopPending || len(be.sentTexts) != 2 || !strings.Contains(be.sentTexts[1].text, "/stop") || fh.countPath(http.MethodGet, "/sessions") != 1 {
		t.Fatalf("late start lost pending stop: state=%s pending=%v notices=%+v", run.State, run.StopPending, be.sentTexts)
	}
	fh.stopStatus, fh.stopResp = http.StatusOK, map[string]any{"already": true}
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
	report := map[string]any{"session_id": open.SessionID, "stopped_by": "app", "stopped_at": now.Add(time.Second)}
	fh.reporters = []map[string]any{report}
	conn.agent.stoppedInApp(t.Context())
	if !open.isOpen() || !pending.StopPending || len(be.sentTexts) != 0 {
		t.Fatal("ambiguous app report settled a stop")
	}
	fh.mu.Lock()
	report["machine_id"] = open.MachineID
	fh.mu.Unlock()
	conn.agent.stoppedInApp(t.Context())
	if open.State != "stopped" || !pending.StopPending || len(be.sentTexts) != 1 {
		t.Fatal("app report did not stop just the matching machine")
	}
}
