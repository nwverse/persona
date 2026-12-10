package models

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherHealthDropsClaudeWhenDiscoveryNoLongerListsIt(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.claude"})
	f.devices[2].ClaudeVersion = "2.1.0"
	f.zshrc = map[string][]proto.Launcher{
		"l4":  {{Name: "codex", Agent: "codex"}},
		"box": {{Name: "work"}},
	}
	f.checks["box/claude"] = proto.LauncherCheck{NotLoggedIn: true, Error: "Not logged in · Please run /login"}
	s.models().RecordHealth(ctx, "l4", "claude", models.HealthResult{Err: "Claude Code has not completed its first-run setup", Source: models.HealthSourceCheck})

	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=claude")
	if r, ok := s.models().LauncherHealth(ctx, "l4", "claude"); ok {
		t.Fatalf("Claude warning survived removal from discovery: %+v", r)
	}
	if r, ok := reloadHealthService(t, s, f).models().LauncherHealth(ctx, "l4", "claude"); ok {
		t.Fatalf("removed Claude warning came back from storage: %+v", r)
	}
	postJSON(t, s, "/api/v1/launchers/health/check?machine=box&launcher=claude")
	if len(f.checked) != 1 || f.checked[0] != "box/claude" {
		t.Fatalf("probe calls: %v, want box/claude only", f.checked)
	}
	if r := healthState(s, "box", "claude"); !r.UnusableForDispatch() || r.Failing() || r.State != models.HealthNotLoggedIn || r.Kind != models.ErrKindNotLoggedIn {
		t.Fatalf("installed Claude's native not-logged-in state was lost: %+v", r)
	}
}

// Saving a provider with a new key, gateway or model drops its failure records on every machine: what failed says
// nothing of the new setup (#1838). A change that does not touch them (its display name) keeps them, as do a
// not_in_terminal record and a usage limit until its known reset; other launchers' records are not touched.
func TestLauncherSaveForgetsItsFailures(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	if rec := request(s, "POST", "/api/v1/launchers", `{"name":"gw","base_url":"https://gw.example.com","model":"m","api_key":"old-test-key"}`); rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	fail := func() {
		s.models().RecordHealth(ctx, "l4", "gw", models.HealthResult{Err: `API Error: 401 {"error":"invalid or missing API key"}`, Source: models.HealthSourceStart})
		s.models().RecordHealth(ctx, "box", "gw", models.HealthResult{Err: "90 秒内没有回答", Source: models.HealthSourceCheck})
		s.models().RecordHealth(ctx, "term", "gw", models.HealthResult{Err: "launcher missing in the terminal", Source: models.HealthSourceStart, Kind: models.ErrKindNotInTerminal})
		reset := time.Now().Add(2 * time.Hour)
		s.models().RecordHealth(ctx, "limited", "gw", models.HealthResult{Err: "You've hit your session limit", Source: models.HealthSourceSession, Kind: models.ErrKindUsageLimit, ResetsAt: &reset})
		s.models().RecordHealth(ctx, "l4", "other", models.HealthResult{Err: `API Error: 401 {"error":"invalid or missing API key"}`, Source: models.HealthSourceStart})
	}
	fail()

	if rec := request(s, "PUT", "/api/v1/launchers/gw", `{"base_url":"https://gw.example.com","model":"m","display_name":"Gateway"}`); rec.Code != 200 {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	if r := healthState(s, "l4", "gw"); !r.Unusable() {
		t.Fatalf("a display name change dropped a failure: %+v", r)
	}

	if rec := request(s, "PUT", "/api/v1/launchers/gw", `{"base_url":"https://gw.example.com","model":"m","api_key":"new-test-key"}`); rec.Code != 200 {
		t.Fatalf("new key: %d %s", rec.Code, rec.Body.String())
	}
	for _, m := range []string{"l4", "box"} {
		if r, ok := s.models().LauncherHealth(ctx, m, "gw"); ok {
			t.Fatalf("%s kept its failure after a new key: %+v", m, r)
		}
	}
	if r := healthState(s, "term", "gw"); r.Kind != models.ErrKindNotInTerminal || !r.Unusable() {
		t.Fatalf("not_in_terminal dropped: %+v", r)
	}
	if r := healthState(s, "limited", "gw"); r.Kind != models.ErrKindUsageLimit || !r.Unusable() {
		t.Fatalf("usage limit dropped before its reset: %+v", r)
	}
	if r := healthState(s, "l4", "other"); !r.Unusable() {
		t.Fatalf("another launcher's record dropped: %+v", r)
	}

	fail()
	if rec := request(s, "PUT", "/api/v1/launchers/gw", `{"base_url":"https://gw.example.com","model":"m2"}`); rec.Code != 200 {
		t.Fatalf("new model: %d %s", rec.Code, rec.Body.String())
	}
	if r, ok := s.models().LauncherHealth(ctx, "l4", "gw"); ok {
		t.Fatalf("kept its failure after a new model: %+v", r)
	}
}
