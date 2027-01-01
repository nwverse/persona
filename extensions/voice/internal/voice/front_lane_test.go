package voice

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/channel"
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

const toWebsite = `{"outcome":"route","lead":"lead1","machine_id":"m"}`

// laneHub is a hub whose front lane says says, with a direction lead "Website".
func laneHub(t *testing.T, says func(text string) (int, string)) *fakeHub {
	hub := newFakeHub(t)
	hub.lane = says
	hub.sessions["lead1"] = &fakeSession{id: "lead1", status: "idle", look: func(s *proto.Session) { s.Title, s.Assistant = "Website", true }}
	return hub
}

// laneCall is a call to the main conversation.
func laneCall(t *testing.T, hub *fakeHub, more map[string]any) (*app, *fakeUpstream, *Plugin) {
	up := boundUpstream(t, false)
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, boundStart("main1", more))
	a.until(ofType("ready"))
	return a, up, pl
}

// A task that belongs to a lead goes there once, as words said on a call, and its result is said under the lead's name.
func TestATaskGoesToItsLead(t *testing.T) {
	var asked atomic.Value
	hub := laneHub(t, func(text string) (int, string) { asked.Store(text); return http.StatusOK, toWebsite })
	hub.reply = func(string) string { return "按钮挪好了" }
	a, up, _ := laneCall(t, hub, nil)
	a.send(map[string]any{"type": "text", "text": "把按钮往上挪一点"})
	m := hub.waitSent(1)
	if m.Session != "lead1" || !strings.HasPrefix(m.Text, "把按钮往上挪一点") || !strings.Contains(m.Text, "回复简短些") || !isVoiceID(m.ID) {
		t.Errorf("sent %+v", m)
	}
	if got := content(up.nextMatch(on("dlg1"))); !strings.Contains(got, "Website") || !strings.Contains(got, "按钮挪好了") {
		t.Errorf("the model is told %s", got)
	}
	if states := a.runStates(m.ID, runDone); states[0] != runSending {
		t.Errorf("run states %v", states)
	}
	if n := len(hub.messages()); n != 1 || asked.Load() != "把按钮往上挪一点" {
		t.Errorf("%d messages were sent, and the lane was asked about %q", n, asked.Load())
	}
}

// Everything the front lane does not surely give to a lead is the bound conversation's, as before.
func TestATaskStaysWithTheBoundConversation(t *testing.T) {
	setVar(t, &laneWait, 200*time.Millisecond)
	for name, tc := range map[string]struct {
		says   func(string) (int, string)
		change func(*fakeHub)
	}{
		"an older hub":         {},
		"the conversation's":   {says: func(string) (int, string) { return http.StatusOK, `{"outcome":"main"}` }},
		"a question":           {says: func(string) (int, string) { return http.StatusOK, `{"outcome":"answer"}` }},
		"no lead named":        {says: func(string) (int, string) { return http.StatusOK, `{"outcome":"route"}` }},
		"an error":             {says: func(string) (int, string) { return http.StatusInternalServerError, `{"error":"x"}` }},
		"no permission":        {says: func(string) (int, string) { return http.StatusForbidden, `{"error":"x"}` }},
		"a late decision":      {says: func(string) (int, string) { time.Sleep(400 * time.Millisecond); return http.StatusOK, toWebsite }},
		"a lead that has gone": {says: func(string) (int, string) { return http.StatusOK, toWebsite }, change: func(h *fakeHub) { delete(h.sessions, "lead1") }},
	} {
		t.Run(name, func(t *testing.T) {
			hub := laneHub(t, tc.says)
			if tc.change != nil {
				tc.change(hub)
			}
			a, up, _ := laneCall(t, hub, nil)
			a.send(map[string]any{"type": "text", "text": "查一下邮件"})
			if m := hub.waitSent(1); m.Session != "main1" {
				t.Errorf("sent %+v", m)
			}
			if got := content(up.nextMatch(on("dlg1"))); !strings.Contains(got, "Persona 主对话这一轮做完了") {
				t.Errorf("the model is told %s", got)
			}
			if n := len(hub.messages()); n != 1 {
				t.Errorf("%d messages were sent", n)
			}
		})
	}
}

// What is not a task for the main conversation is not asked about.
func TestTheLaneIsNotAsked(t *testing.T) {
	says := func(t *testing.T) func(string) (int, string) {
		return func(text string) (int, string) { t.Errorf("asked about %q", text); return http.StatusOK, toWebsite }
	}
	t.Run("an answer", func(t *testing.T) {
		hub := laneHub(t, says(t))
		a, _, _ := laneCall(t, hub, nil)
		a.send(map[string]any{"type": "text", "text": "回答：用第二个"})
		if m := hub.waitSent(1); m.Session != "main1" {
			t.Errorf("sent %+v", m)
		}
	})
	t.Run("a call bound to an agent", func(t *testing.T) {
		hub := laneHub(t, says(t))
		hub.sessions["a1"] = &fakeSession{id: "a1", status: "idle", look: func(s *proto.Session) { s.Agent = "claude" }}
		a := dialApp(t, testPlugin(t, liveProvider(boundUpstream(t, false)), hub.server(t)), boundStart("a1", nil))
		a.until(ofType("ready"))
		a.send(map[string]any{"type": "text", "text": "把按钮往上挪一点"})
		if m := hub.waitSent(1); m.Session != "a1" {
			t.Errorf("sent %+v", m)
		}
	})
}

// A send that the lead refused goes to the lead again, whatever the lane would say now, and under the same id.
func TestAResendKeepsItsLead(t *testing.T) {
	var asked, tries atomic.Int32
	hub := laneHub(t, func(string) (int, string) {
		if asked.Add(1) > 1 {
			return http.StatusOK, `{"outcome":"main"}`
		}
		return http.StatusOK, toWebsite
	})
	hub.onSend = func(m sentMsg) (int, string) {
		if tries.Add(1) == 1 {
			return http.StatusConflict, `{"error":"busy","code":"conflict"}`
		}
		return 0, ""
	}
	a, up, _ := laneCall(t, hub, nil)
	a.send(map[string]any{"type": "text", "text": "把按钮往上挪一点"})
	refused := a.until(runIn(runRefused))
	if got := content(up.nextMatch(on("dlg1"))); !strings.Contains(got, "Website") {
		t.Errorf("the model is told %s", got)
	}
	a.send(map[string]any{"type": "resend", "id": refused["id"]})
	if m := hub.waitSent(1); m.Session != "lead1" || m.ID != refused["id"] || asked.Load() != 1 {
		t.Errorf("sent %+v, and the lane was asked %d times", m, asked.Load())
	}
}

// A send in doubt may have arrived at the lead: it goes to nobody else.
func TestALeadInDoubtIsTheOnlyOne(t *testing.T) {
	hub := laneHub(t, func(string) (int, string) { return http.StatusOK, toWebsite })
	var tries atomic.Int32
	hub.onSend = func(sentMsg) (int, string) { tries.Add(1); return http.StatusBadGateway, `{}` }
	a, _, _ := laneCall(t, hub, nil)
	a.send(map[string]any{"type": "text", "text": "把按钮往上挪一点"})
	a.until(runIn(runUnknown))
	if n := tries.Load(); n != 1 || len(hub.messages()) != 0 {
		t.Errorf("sent %d times: %+v", n, hub.messages())
	}
}

// A call picked up again finds the run where it went.
func TestResumeFindsTheLead(t *testing.T) {
	hub := laneHub(t, func(string) (int, string) { return http.StatusOK, toWebsite })
	hub.manual = true
	a, _, pl := laneCall(t, hub, nil)
	a.send(map[string]any{"type": "text", "text": "把按钮往上挪一点"})
	m := hub.waitSent(1)
	a.until(runIn(runSent))
	_ = a.c.CloseNow()
	hub.add("lead1", proto.Item{Role: "assistant", Kind: proto.KindText, Text: "按钮挪好了"})
	hub.end("lead1")
	again := dialApp(t, pl, boundStart("main1", map[string]any{"resume": map[string]any{"runs": []map[string]any{
		{"id": m.ID, "msg_ids": []string{m.ID}, "task": "把按钮往上挪一点", "base_seq": 0, "started_at": stamp(time.Now()), "state": runWorking}}}}))
	again.until(ofType("ready"))
	again.until(func(f map[string]any) bool { return f["type"] == "run" && f["id"] == m.ID && f["state"] == runDone })
}

// An extension that restarted does not know that a run went to a lead. It must not ask for the task again: the lead may
// have done it.
func TestResumeAfterARestartAsksForNothingAgain(t *testing.T) {
	var skew atomic.Int64
	setVar(t, &clock, func() time.Time { return time.Now().Add(time.Duration(skew.Load())) })
	hub := laneHub(t, nil)
	up := boundUpstream(t, false)
	a := dialApp(t, testPlugin(t, liveProvider(up), hub.server(t)), boundStart("main1", map[string]any{"resume": map[string]any{"runs": []map[string]any{
		{"id": "voice-00000000000000aa", "msg_ids": []string{"voice-00000000000000aa"}, "task": "把按钮往上挪一点", "base_seq": 0, "started_at": stamp(time.Now()), "state": runWorking}}}}))
	a.until(ofType("ready"))
	skew.Store(int64(channel.QueuedMost + time.Minute))
	if f := a.until(func(f map[string]any) bool {
		return f["type"] == "run" && (f["state"] == runUnknown || f["state"] == runFailed || f["state"] == runDone)
	}); f["state"] != runUnknown {
		t.Errorf("the run ends as %v", f)
	}
}

// "Stop" is for the bound conversation. A lead that stopped for its own reasons is still told.
func TestStoppingTheConversationLeavesTheLead(t *testing.T) {
	c := &conversation{target: &boundTarget{MachineID: "m", SessionID: "main1", Kind: "main"}}
	tr := &tracker{c: c}
	tr.stopAsked.Store(time.Now().UnixNano())
	at := voiceRun{}
	at.Started = time.Now()
	if !tr.stoppedByVoice(&at) {
		t.Error("the conversation's own run was not stopped by voice")
	}
	at.lead = &lead{at: linkKey{"m", "lead1"}}
	if tr.stoppedByVoice(&at) {
		t.Error("the lead's run counts as stopped by voice")
	}
}

// A call may rest while a lead works for it, as while the bound conversation does.
func TestWorksWhileALeadDoes(t *testing.T) {
	tr := &tracker{}
	tr.obs.on, tr.obs.key = true, linkKey{"m", "main1"}
	r := &voiceRun{State: runWorking, lead: &lead{at: linkKey{"m", "lead1"}}}
	r.MachineID, r.SessionID = "m", "lead1"
	tr.runs = []*voiceRun{r}
	if !tr.works() {
		t.Error("the lead works, and the call does not know")
	}
	if r.waiting = true; tr.works() {
		t.Error("the lead waits on the user, who may speak at any moment")
	}
}

func TestLeadRunsAreBounded(t *testing.T) {
	var l leadRuns
	for i := range leadRunsMost + 2 {
		l.keep(fmt.Sprint(i), &lead{})
	}
	if l.of("0") != nil || l.of("1") != nil || l.of("2") == nil || len(l.runs) != leadRunsMost || !slices.Contains(l.ids, fmt.Sprint(leadRunsMost+1)) {
		t.Errorf("kept %d of them: %v", len(l.runs), l.ids)
	}
}
