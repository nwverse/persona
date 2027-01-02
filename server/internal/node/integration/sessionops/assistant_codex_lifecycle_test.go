package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex assistant integration cases moved from the node root: they enter through the public
// RPC surface (assistant.warm / assistant.send / session.speed / sessions.list)
// and the fake codex app-server CLI installed in the isolated test HOME.

func TestCodexAssistantStartSpeedPrecedesFirstTurn(t *testing.T) {
	for _, tc := range []struct {
		name, tier, refuse string
	}{
		{name: "Fast and effort stay independent", tier: "priority"},
		{name: "untouched start has no speed override"},
		{name: "a native refusal prevents the first turn", tier: "priority", refuse: "Fast unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.installCodex()
			c.finds("thread/start", map[string]any{
				"thread": map[string]any{"id": codexThread, "path": ""}, "model": "example", "serviceTier": "default",
			})
			c.finds("model/list", map[string]any{"data": []any{map[string]any{
				"model": "example", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}},
			}}})
			n.shellOffers("cx_test() { command codex \"$@\"; }\n")
			cwd := startAssistantDir()

			// Adopt an already-open warm thread: even then the explicit choice is applied before its first turn.
			if rep := n.call("assistant.warm", map[string]any{"cwd": cwd, "launcher": "cx_test", "effort": "high"}); rep.result == "" {
				t.Fatalf("assistant.warm: %+v", rep)
			}
			n.until("warm spare ready", func() bool { return n.node.Assistants().Spare() != nil })

			if tc.refuse != "" {
				c.finds("thread/settings/update", codexRefusal{Code: -32000, Message: tc.refuse})
			}
			rep := n.call("assistant.send", map[string]any{
				"cwd": cwd, "launcher": "cx_test", "text": "hello",
				"permission_mode": proto.ModeBypass, "effort": "high",
				"service_tier": tc.tier,
			})
			if tc.refuse != "" {
				if rep.result != "" || len(c.got("turn/start")) != 0 {
					t.Fatalf("refused speed delivered a turn: %+v", rep)
				}
				if rep.code != "assistant_service_tier_refused" {
					t.Fatalf("native refusal lost its code: %+v", rep)
				}
				if n.node.Assistants().Has(codexThread) || n.node.Assistants().Spare() != nil {
					t.Fatalf("refused start left a process: registered %t spare %p", n.node.Assistants().Has(codexThread), n.node.Assistants().Spare())
				}
				if _, known := savedRecord(n, codexThread); known {
					t.Fatal("refused start persisted a conversation")
				}
				if _, listed := listRows(n)[codexThread]; listed {
					t.Fatalf("refused start is still listed")
				}
				return
			}
			id := startAssistantReplyOf(t, rep).SessionID
			if id != codexThread {
				t.Fatalf("start id = %q, want %q", id, codexThread)
			}
			updates := c.got("thread/settings/update")
			if tc.tier == "" {
				if len(updates) != 0 {
					t.Fatalf("untouched start changed native speed: %v", updates)
				}
			} else {
				if len(updates) != 1 {
					t.Fatalf("speed updates: %v", updates)
				}
				var params map[string]any
				_ = json.Unmarshal([]byte(updates[0]), &params)
				if len(params) != 2 || params["threadId"] != codexThread || params["serviceTier"] != "priority" {
					t.Fatalf("speed changed other settings: %v", params)
				}
			}
			turns := c.got("turn/start")
			if len(turns) != 1 {
				t.Fatalf("first turns: %v", turns)
			}
			var turn map[string]any
			_ = json.Unmarshal([]byte(turns[0]), &turn)
			if turn["effort"] != "high" {
				t.Fatalf("speed changed effort: %v", turn)
			}
			speedAt := batch3CodexCallOrder(c, "thread/settings/update")
			turnAt := batch3CodexCallOrder(c, "turn/start")
			if tc.tier != "" && (speedAt < 0 || speedAt > turnAt) {
				t.Fatalf("speed was not acknowledged before the first turn: update %d turn %d", speedAt, turnAt)
			}
		})
	}
}

func TestAssistantServiceTierRefusesBeforeNormalization(t *testing.T) {
	for _, tc := range []struct {
		name, id, code string
		guest          bool
	}{
		{name: "a resumed guest cannot lose the tier with its options", id: codexThread, code: "assistant_service_tier_start_only", guest: true},
		{name: "a non-Codex start is coded and never spawns", code: "assistant_service_tier_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saved map[string]any
			if tc.guest {
				saved = map[string]any{tc.id: recordtest.Row{Launcher: "claude", Guest: []string{"lark_agent_reply"}}}
			}
			n := startNodeWith(t, nil, saved)
			n.configure()
			rep := n.call("assistant.send", map[string]any{
				"session_id": tc.id, "cwd": startAssistantDir(), "launcher": "claude",
				"text": "hello", "permission_mode": proto.ModeBypass, "service_tier": "priority",
			})
			if rep.result != "" || rep.code != tc.code {
				t.Fatalf("start: %+v, want code %q", rep, tc.code)
			}
			if processes := n.node.Assistants().Count(); processes != 0 {
				t.Fatalf("refused request spawned %d processes", processes)
			}
		})
	}
}

func TestCodexAssistantSpeed(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	c := n.installCodex()
	c.finds("thread/start", map[string]any{
		"thread": map[string]any{"id": codexThread, "path": ""},
		"model":  "example", "serviceTier": "default",
	})
	c.finds("model/list", map[string]any{"data": []any{map[string]any{
		"model": "example", "id": "alias",
		"serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}},
	}}})
	rep := n.call("assistant.send", map[string]any{"launcher": "codex", "cwd": startAssistantDir(), "text": ""})
	id := startAssistantReplyOf(t, rep).SessionID
	row := listRows(n)[id]
	if row.ServiceTier != "default" || len(row.ServiceTiers) != 2 {
		t.Fatalf("assistant speed missing: %+v", row)
	}
	if set := n.ask("session.speed", id, map[string]any{"service_tier": "priority"}); set.result == "" {
		t.Fatalf("session.speed(priority): %+v", set)
	}
	requests := c.got("thread/settings/update")
	if len(requests) != 1 {
		t.Fatalf("speed requests: %v", requests)
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(requests[0]), &params); err != nil {
		t.Fatal(err)
	}
	if len(params) != 2 || params["serviceTier"] != "priority" || params["threadId"] != codexThread {
		t.Fatalf("speed changed other settings: %v", params)
	}
	if got := listRows(n)[id]; got.ServiceTier != "priority" {
		t.Fatalf("Fast was not acknowledged: %+v", got)
	}
	c.tells("thread/settings/updated", map[string]any{"threadSettings": map[string]any{"model": "example", "serviceTier": nil}})
	n.until("native Standard synchronized", func() bool {
		return listRows(n)[id].ServiceTier == "default"
	})
	c.finds("thread/settings/update", codexRefusal{Code: -32000, Message: "speed unavailable"})
	if refused := n.ask("session.speed", id, map[string]any{"service_tier": "priority"}); refused.result != "" {
		t.Fatalf("native refusal became success: %+v", refused)
	}
	if got := listRows(n)[id]; got.ServiceTier != "default" {
		t.Fatalf("refused speed was advertised: %+v", got)
	}
}

func TestAssistantCodexLiveChecklist(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	c := n.installCodex()
	id := n.startCodex(c, nil)

	c.tells("turn/plan/updated", map[string]any{
		"turnId": "turn-1",
		"plan": []map[string]any{
			{"step": "Inspect parser", "status": "completed"},
			{"step": "Run tests", "status": "inProgress"},
		},
	})
	c.tells("turn/plan/updated", map[string]any{
		"threadId": "other-thread",
		"turnId":   "turn-1",
		"plan":     []any{},
	})
	// Same-thread FIFO barrier on an independent field so the preceding other-thread notification
	// has been processed before asserting that the live checklist stayed intact.
	c.tells("thread/settings/updated", map[string]any{
		"threadSettings": map[string]any{"serviceTier": "priority"},
	})
	n.until("same-thread barrier after ignored other-thread plan", func() bool {
		return listRows(n)[id].ServiceTier == "priority"
	})
	if plan := listRows(n)[id].Plan; plan == nil || plan.Done != 1 || plan.Total != 2 || plan.Current != "Run tests" {
		t.Fatalf("headless live checklist = %+v, want Done=1 Total=2 Current=%q", plan, "Run tests")
	}
	c.tells("turn/plan/updated", map[string]any{"turnId": "turn-1", "plan": []any{}})
	n.until("headless checklist cleared", func() bool {
		return listRows(n)[id].Plan == nil
	})
}

// The effort left to the model (auto) is no effort in turn/start: Codex takes only its own levels.
func TestCodexTurnWithoutEffortOnAuto(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	c := n.installCodex()
	cwd := startAssistantDir()
	rollout := writeRollout(t, n.codexHome, codexThread, cwd)
	c.finds("thread/start", threadAt(rollout))

	rep := n.call("assistant.send", map[string]any{
		"launcher": "codex", "cwd": cwd, "text": "你好",
		"permission_mode": "default", "effort": "auto",
	})
	startAssistantReplyOf(t, rep)
	ts := c.got("turn/start")
	if len(ts) != 1 {
		t.Fatalf("turn/start sent %d times", len(ts))
	}
	var turn map[string]any
	if err := json.Unmarshal([]byte(ts[0]), &turn); err != nil {
		t.Fatal(err)
	}
	if _, ok := turn["effort"]; ok {
		t.Fatalf("turn/start carries effort %v for auto", turn["effort"])
	}
}

func TestAssistantCodexStartRejectsInvalidConfigModel(t *testing.T) {
	t.Run("empty model fails fast when init CodexHome config has display name", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.installCodex()
		if err := os.WriteFile(filepath.Join(n.codexHome, "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rep := n.call("assistant.send", map[string]any{"launcher": "codex", "cwd": startAssistantDir(), "text": "hello"})
		if rep.result != "" || rep.code != "codex_invalid_config_model" || !strings.Contains(rep.message, "gpt-6.2-sol") {
			t.Fatalf("got %+v, want codex_invalid_config_model suggesting gpt-6.2-sol", rep)
		}
		if len(c.got("thread/start")) != 0 || len(c.got("thread/resume")) != 0 {
			t.Fatalf("expected fail-fast before thread/start or thread/resume")
		}
	})

	t.Run("explicit model bypasses invalid config.toml model", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.installCodex()
		if err := os.WriteFile(filepath.Join(n.codexHome, "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rep := n.call("assistant.send", map[string]any{
			"launcher": "codex", "cwd": startAssistantDir(), "text": "hello", "model": "gpt-6.2-sol",
		})
		startAssistantReplyOf(t, rep)
		if len(c.got("thread/start")) != 1 {
			t.Fatalf("expected thread/start call, got %d", len(c.got("thread/start")))
		}
	})
}
