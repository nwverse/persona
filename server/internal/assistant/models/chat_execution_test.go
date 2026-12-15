package models

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChatModelCatalog(t *testing.T) {
	c, f := pickFixtureM8(t)
	f.agentModels = map[string][]proto.AgentModel{"gw": {{ID: "m1"}, {ID: "m2"}}}
	q := assistantwire.ChatModelQuery{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "main"}, Candidate: "m2", Lang: "en"}
	cat, err := c.SessionExecutionView(t.Context(), q, nil, func(_ context.Context, _, _ string, p map[string]any, _ i18n.Lang) error {
		p["launcher"], p["model"], p["effort"] = "gw", "m1", "high"
		return nil
	})
	if err != nil || !cat.CandidateListed || cat.Current.Runtime != "claude" || cat.Current.Channel == "" || cat.Current.Model != "m1" || cat.Current.Effort != "high" {
		t.Fatalf("view %+v, %v", cat.Current, err)
	}
	for _, e := range append([]string{"none", "auto", "ultra", "minimal"}, proto.EffortLevels...) {
		if !slices.Contains(cat.Efforts, e) {
			t.Fatal(e)
		}
	}
	f.setSessions("server", proto.Session{SessionID: "closed", Assistant: true, Archived: true})
	for _, id := range []string{"missing", "closed"} {
		q.Target.SessionID = id
		if _, err := c.SessionExecutionView(t.Context(), q, nil, nil); err == nil {
			t.Fatal(id)
		}
	}
}

func TestChatModelAliases(t *testing.T) {
	var rows []proto.CombinationVerdict
	for _, name := range []string{"claude-opus", "claude-sonnet", "claude-haiku", "claude-fable", "gpt-5", "gemini-3", "other"} {
		rows = append(rows, proto.CombinationVerdict{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: name}, Level: proto.CombinationAllowed})
	}
	rows = append(rows, proto.CombinationVerdict{Spec: proto.ExecutionSpec{Runtime: "claude", Model: "claude-fable-blocked"}, Level: proto.CombinationBlocked})
	aliases := (ExecDecl{}).chatAliases("server", rows)
	for _, name := range []string{"opus", "sonnet", "haiku", "fable", "gemini", "gpt", "claude"} {
		if !slices.ContainsFunc(aliases, func(a assistantwire.ChatModelAlias) bool { return a.Name == name }) {
			t.Fatalf("missing %s: %+v", name, aliases)
		}
	}
	for _, a := range aliases {
		if a.Spec.Channel != "gw" {
			t.Fatalf("blocked alias %+v", a)
		}
	}
}

func TestChatStartPartial(t *testing.T) {
	c, _ := pickFixtureM8(t)
	for _, patch := range []proto.ExecutionSpec{{Model: "m1"}, {Effort: "high"}} {
		p, err := c.ChatStart(t.Context(), "server", assistantwire.StartParams{}, patch, nil)
		if err != nil || !p.RequireLauncher || p.Runtime != "claude" || p.Channel == "" || p.Model != "m1" || p.Effort != patch.Effort {
			t.Fatalf("patch %+v -> %+v, %v", patch, p, err)
		}
	}
}
