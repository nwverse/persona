package integration_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type noGivenIDDevices struct{ busDevices }

func (noGivenIDDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorGivenID
}

type noOpencodeDevices struct{ busDevices }

func (noOpencodeDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorOpencode
}

// A visitor's conversation on OpenCode runs under the id it is given, theirs before the computer is asked, and has none of
// the owner's tools. OpenCode's Agents are refused. What the computer refuses, at the start or later, and a computer that is
// too old, are told in the visitor's language, with nothing of the owner's.
func TestAVisitorsConversationOnOpenCode(t *testing.T) {
	w, devices, on := refusalWorld(t)
	on("launcher.opencode")
	w.hub.fleetTestHub.mu.Lock()
	for i := range w.hub.launchers["server"] {
		l := &w.hub.launchers["server"][i]
		l.Assistant, l.PromptOptional = l.Assistant || l.Name == "opencode", true
	}
	w.hub.fleetTestHub.mu.Unlock()
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	turn := func(sender, request string) error {
		return peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(request), MessageID: "om_1",
			ChatID: assistantwire.LarkxDMRequestChatID("oc_" + sender), SenderID: assistantwire.LarkxDMSenderID(sender), Question: "项目怎么样了？", Mode: "auto", Review: "rules", // i18n-ignore: a visitor's question
			FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
	}
	var full string
	w.hub.on(func(method, id string) {
		if full = id; method != assistant.DeviceAssistantSend || w.keptStart(id) == "" {
			t.Errorf("%s of %s reached the computer before it was kept as the visitor's", method, id)
		}
	}, nil)
	must(t, turn("ou_open", "req_open"))
	w.hub.settle()
	if c := w.on("visitor", full, true); !strings.HasPrefix(full, "opencode-") || slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
		t.Fatalf("%q has the owner's tools", full)
	}
	w.hub.on(nil, nil)
	before := len(w.hub.agentStarts())
	if text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/a","launcher":"opencode","prompt":"check"}`); !denied || len(w.hub.agentStarts()) != before {
		t.Errorf("started an Agent on OpenCode: %s", text)
	}
	if out, denied := w.on("visitor", full, true).Call("larkx_guest_reply", `{"request_id":"req_open","text":"On track."}`); denied {
		t.Fatalf("no answer from it: %s", out)
	}
	told := func(when, key string, err error) {
		t.Helper()
		var re *rpc.Error
		if want := i18n.T(i18n.ZhHans, "assistant-feishu.larkx_dm_start_refused"+key); !errors.As(err, &re) || re.Code != "guest_start_refused" || re.Message != want {
			t.Errorf("%s: told %v, want %q", when, err, want)
		}
	}
	refuses := func(code string) error {
		return &rpc.Error{Code: code, Message: "/home/u/bin/persona on server did not start for " + full}
	}
	w.hub.list("server", proto.Session{MachineID: "server", SessionID: full, Status: proto.StatusOffline, Cwd: "/home/u/.persona/assistant"})
	w.hub.node(assistantwire.DeviceSessionSendOnce, func(map[string]any) (any, error) { return nil, refuses("visitor_unsupported") })
	told("a later message its computer refuses", "_launcher", turn("ou_open", "req_later"))
	for code, key := range map[string]string{"visitor_unsupported": "_launcher", "visitor_system_unsupported": "_system", "visitor_session_mismatch": ""} {
		w.hub.on(nil, func(method, _ string) error {
			return map[bool]error{true: refuses(code)}[method == assistant.DeviceAssistantSend]
		})
		told("a start its computer refuses", key, turn("ou_"+code, "req_"+code))
	}
	w.hub.on(func(method, id string) { t.Errorf("%s of %s reached a computer that is too old", method, id) }, nil)
	peer = overBusWithDevices(w, noOpencodeDevices{devices})
	told("a computer that is too old", "_outdated", turn("ou_old", "req_old"))

	// The user's own OpenCode server: a runtime of its own, which no update of the computer lets a visitor on.
	w.hub.fleetTestHub.mu.Lock()
	for i := range w.hub.launchers["server"] {
		if l := &w.hub.launchers["server"][i]; l.Name == "opencode" {
			l.Source, l.Agent = "opencode-4242", "opencode"
		}
	}
	w.hub.fleetTestHub.mu.Unlock()
	for name, d := range map[string]assistant.Devices{"new": piVisitorDevices{devices}, "old": noOpencodeDevices{devices}} {
		peer = overBusWithDevices(w, d)
		told("the user's own OpenCode server on a computer that is "+name, "_launcher", turn("ou_own_"+name, "req_own_"+name))
	}
}

// A visitor's conversation on Kiro, and the Agents it starts on Hermes and Kiro, run under the ids they are
// given: the visitor's before the computer is asked, with none of the owner's tools, also after a restart.
func TestVisitorsOnRuntimesThatTakeAnID(t *testing.T) {
	w := newVisitorWorld(t)
	on := func(name, source, agent string, conversations bool) proto.Launcher {
		return proto.Launcher{Name: name, Source: source, Agent: agent, Assistant: conversations, PromptOptional: true}
	}
	launchers := []proto.Launcher{on("kiro", "kiro", "kiro", true), on("hermes", "hermes", "hermes", false)}
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], launchers...)
	w.hub.fleetTestHub.mu.Unlock()
	var allowed []proto.DiscoveredOptInEntry
	for _, l := range launchers {
		allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: l.Name, Enabled: true})
	}
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.kiro"}}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	var full string
	w.hub.on(func(method, id string) {
		if method == assistant.DeviceAssistantSend {
			full = id
		}
		if w.keptStart(id) == "" {
			t.Errorf("%s of %s reached the computer before it was kept as the visitor's", method, id)
		}
	}, nil)
	var out map[string]any
	must(t, peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
		RequestID: "req_given", MessageID: "msg_given", ChatID: "oc_given", SenderID: assistantwire.LarkxDMSenderID("ou_given"),
		Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out))
	w.hub.settle()
	if !strings.HasPrefix(full, "kiro-") {
		t.Fatalf("no conversation on Kiro: %q", full)
	}
	ids := []string{full}
	for _, l := range launchers {
		text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/`+l.Name+`","launcher":"`+l.Name+`","prompt":"check the project"}`)
		w.hub.settle()
		starts := w.hub.agentStarts()
		if denied || len(starts) == 0 {
			t.Fatalf("%s: %s", l.Name, text)
		}
		p := starts[len(starts)-1]
		id, _ := p["session_id"].(string)
		if p["launcher"] != l.Name || p["visitor"] != true || p["visitor_runtime"] != l.Source || id == "" || w.keptStart(id) == "" || !strings.Contains(text, id) {
			t.Errorf("%s was sent unbound: %v (%s)", l.Name, p, text)
		}
		ids = append(ids, id)
	}
	check := func(when string) {
		for _, id := range ids {
			c := w.on(when, id, id == full)
			if slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
				t.Errorf("%s: %s has the owner's tools", when, id)
			}
		}
	}
	check("the visitor")
	w.hub.on(nil, nil)
	w.answersUnder("another-session")
	if text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/other","launcher":"hermes","prompt":"check the project"}`); !denied || strings.Contains(text, "another-session") ||
		w.keptStart("another-session") != "" || !slices.ContainsFunc(w.stoppedNow(), func(s string) bool { return strings.Contains(s, "another-session") }) {
		t.Errorf("an answer under another id was not stopped and refused: %s; stopped %v", text, w.stoppedNow())
	}
	w.answersUnder("")
	w.hub.settle()
	w.restart(w.db)
	check("after a restart")
	w.devices = func() assistant.Devices { return noGivenIDDevices{devices} }
	w.restart(w.db)
	before := len(w.hub.agentStarts())
	if _, denied := w.on("on an older computer", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/old","launcher":"hermes","prompt":"check the project"}`); !denied || len(w.hub.agentStarts()) != before {
		t.Error("started on a computer that does not hold the runtime to its id")
	}
}

// The owner sets a launcher for visitors and hides it from the pickers: a visitor's conversation still runs on it, and so do
// its Agents on theirs. A hidden launcher the owner did not set for that is refused as before, whoever names it.
func TestVisitorsUseAHiddenLauncherOnlyWhereTheOwnerSetIt(t *testing.T) {
	const conversations, agents = models.PurposeLarkxGuest, models.PurposeLarkxGuestAgent
	kiro, opencode, hermes := assistantwire.ModelBinding{Provider: "launcher.kiro"}, assistantwire.ModelBinding{Provider: "launcher.opencode"}, assistantwire.ModelBinding{Provider: "launcher.hermes"}
	named := func(launcher string) string {
		return `{"machine":"server","cwd":"/home/u/work/a","prompt":"check"` + map[bool]string{true: `,"launcher":"` + launcher + `"`}[launcher != ""] + `}`
	}
	for _, c := range []struct {
		name     string
		settings map[string]models.ModelRecord
		on       string // where the conversation runs ("" refused)
		agent    string // what its Agent's start names
		agentOn  string // where that runs ("" refused)
	}{
		{"Kiro for conversations", map[string]models.ModelRecord{conversations: {Binding: kiro}}, "kiro", "kiro", ""},
		{"OpenCode for conversations", map[string]models.ModelRecord{conversations: {Binding: opencode}}, "opencode", "kiro", ""},
		{"Hermes for their Agents", map[string]models.ModelRecord{conversations: {Binding: opencode}, agents: {Binding: hermes}}, "opencode", "", "hermes"},
		{"another than the one for their Agents", map[string]models.ModelRecord{conversations: {Binding: opencode}, agents: {Binding: hermes}}, "opencode", "kiro", ""},
		{"Kiro for the owner's Main chat alone", map[string]models.ModelRecord{"assistant": {Binding: kiro}}, "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, devices, _ := refusalWorld(t)
			names := []string{"kiro", "opencode", "hermes"}
			var allowed []proto.DiscoveredOptInEntry
			w.hub.fleetTestHub.mu.Lock()
			w.hub.launchers["server"] = slices.DeleteFunc(w.hub.launchers["server"], func(l proto.Launcher) bool { return slices.Contains(names, l.Name) })
			for _, name := range names {
				w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: name, Source: name, Agent: name, Assistant: name != "hermes", PromptOptional: true})
				allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: name, Enabled: true})
			}
			w.hub.fleetTestHub.mu.Unlock()
			must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
			must(t, w.db.PutSetting(t.Context(), models.LaunchersHiddenKey, names))
			for purpose, r := range c.settings {
				r.Revision = 1
				must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(purpose), r))
			}
			w.restart(w.db)
			full := ""
			w.hub.on(func(method, id string) {
				if method == assistant.DeviceAssistantSend {
					full = id
				}
			}, nil)
			err := overBusWithDevices(w, piVisitorDevices{devices}).Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: "req_hidden", MessageID: "om_1", ChatID: "oc_hidden",
				SenderID: "ou_hidden", Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
			w.hub.settle()
			if c.on == "" {
				if err == nil || full != "" {
					t.Fatalf("ran as %q: %v", full, err)
				}
				return
			}
			if err != nil || !strings.HasPrefix(full, c.on+"-") || w.keptStart(full) == "" {
				t.Fatalf("not run on %s: %q, %v", c.on, full, err)
			}
			before := len(w.hub.agentStarts())
			text, denied := w.on("visitor", full, true).Call("agent_start", named(c.agent))
			w.hub.settle()
			starts := w.hub.agentStarts()[before:]
			if c.agentOn == "" {
				if !denied || len(starts) != 0 {
					t.Fatalf("a visitor's Agent runs on a launcher the owner hid: %v (%s)", starts, text)
				}
			} else if denied || len(starts) != 1 || starts[0]["launcher"] != c.agentOn || starts[0]["visitor_runtime"] != c.agentOn {
				t.Fatalf("no Agent on %s: %v (%s)", c.agentOn, starts, text)
			}
		})
	}
}
