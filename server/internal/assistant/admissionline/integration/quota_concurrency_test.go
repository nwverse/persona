package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func (d *poolScopeDevices) UsageQuotaDocuments() []devices.UsageQuotaDocument { return d.quotaDocs }

func TestQuotaConcurrencyDoesNotGateStarts(t *testing.T) {
	for _, withQuota := range []bool{false, true} {
		name := "without document"
		if withQuota {
			name = "with lower gateway limit"
		}
		t.Run(name, func(t *testing.T) {
			group := assistantwire.LauncherGroup{
				Name: "shared", Launchers: []string{"agy", "claude"}, Cap: 3,
				QuotaPool: &assistantwire.GatewayQuotaPool{Source: "source", Provider: "auto"},
			}
			e := newPoolScopeEnv(t, map[string]any{"launcher_groups": []assistantwire.LauncherGroup{group}}, nil)
			if withQuota {
				doc := json.RawMessage(`{"schema":"quota/1","pools":[{"id":"p","provider":"claude",
					"pool_kind":"unlimited","launchers":["agy","claude"],"max_concurrency":1}]}`)
				e.devs.quotaDocs = []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("source", "", doc, time.Now(), false)}
			}
			check := func(used int) {
				t.Helper()
				code, body := e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
				var view assistantwire.AdmissionView
				if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil ||
					len(view.Settings.LauncherGroups) != 1 || view.Settings.LauncherGroups[0].Cap != 3 {
					t.Fatalf("admission GET = %d %s", code, body)
				}
				if !withQuota {
					if strings.Contains(body, "quota_concurrency") {
						t.Fatalf("unexpected diagnostic: %s", body)
					}
					return
				}
				want := assistantwire.QuotaConcurrency{Group: "shared", Cap: 3, MaxConcurrency: 1,
					SuggestedCap: 1, InFlight: used, OverLimit: used > 1}
				if got := view.QuotaConcurrency; len(got) != 1 || got[0] != want {
					t.Fatalf("diagnostic = %+v, want %+v", got, want)
				}
			}

			e.addWorkingTodo("running", "machine-a", "machine-a", "running", "claude")
			check(1)
			start := func(machine string) proto.ToolResult {
				return e.agentStart(map[string]any{"machine": machine, "launcher": "agy", "cwd": "/tmp/work", "prompt": "Start work"})
			}
			// Hold each start at the fake node, after admission but before the session is linked.
			hold := func(machine string) func() {
				t.Helper()
				entered, release := e.hub.pauseMachine(machine)
				t.Cleanup(release)
				done := make(chan proto.ToolResult, 1)
				go func() { done <- start(machine) }()
				select {
				case <-entered:
				case res := <-done:
					t.Fatalf("start returned before reaching %s: %+v", machine, res)
				case <-time.After(5 * time.Second):
					t.Fatalf("start did not reach %s", machine)
				}
				return func() {
					release()
					if res := <-done; res.IsError {
						t.Fatalf("start on %s failed: %+v", machine, res)
					}
				}
			}
			first := hold("machine-b")
			check(2)
			second := hold("machine-a")
			check(3)
			first()
			check(2)
			e.addWorkingTodo("another", "machine-b", "machine-b", "other", "agy")
			check(3)
			if res := start("machine-b"); !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "shared") {
				t.Fatalf("expected refusal at manual cap: %+v", res)
			}
			second()
			e.markSessionIdle("machine-b", "other")
			check(1)
			e.markSessionIdle("machine-a", "running")
			check(0)
			// PUT response keeps the same read-only quota_concurrency contract as GET so UI saves do not drop diagnostics.
			code, body := e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
			var cur assistantwire.AdmissionView
			if code != http.StatusOK || json.Unmarshal([]byte(body), &cur) != nil {
				t.Fatalf("admission GET before PUT = %d %s", code, body)
			}
			putBody, err := json.Marshal(map[string]any{"expected_revision": cur.Revision, "settings": cur.Settings})
			if err != nil {
				t.Fatal(err)
			}
			putCode, putResp := e.callHTTP(http.MethodPut, "/api/v1/assistant/admission", string(putBody))
			var saved assistantwire.AdmissionView
			if putCode != http.StatusOK || json.Unmarshal([]byte(putResp), &saved) != nil {
				t.Fatalf("admission PUT = %d %s", putCode, putResp)
			}
			if withQuota {
				want := assistantwire.QuotaConcurrency{Group: "shared", Cap: 3, MaxConcurrency: 1, SuggestedCap: 1, InFlight: 0, OverLimit: false}
				if len(saved.QuotaConcurrency) != 1 || saved.QuotaConcurrency[0] != want {
					t.Fatalf("PUT diagnostic = %+v, want %+v", saved.QuotaConcurrency, want)
				}
			} else if strings.Contains(putResp, "quota_concurrency") {
				t.Fatalf("unexpected PUT diagnostic: %s", putResp)
			}
		})
	}
}

func TestQuotaConcurrencyOmitsGatewayBindingConflictsHTTP(t *testing.T) {
	doc := json.RawMessage(`{"schema":"quota/1","pools":[{"id":"p","provider":"codex",
		"pool_kind":"metered","launchers":["codex"],"max_concurrency":1}]}`)
	team := assistantwire.LauncherGroup{Name: "team", Launchers: []string{"codex"}, Cap: 3}
	g1 := assistantwire.LauncherGroup{Name: "g1", Launchers: []string{"sib-a"}, Cap: 2,
		QuotaPool: &assistantwire.GatewayQuotaPool{Source: "gw-a", Provider: "auto"}}
	g2 := assistantwire.LauncherGroup{Name: "g2", Launchers: []string{"sib-b"}, Cap: 2,
		QuotaPool: &assistantwire.GatewayQuotaPool{Source: "gw-b", Provider: "auto"}}

	e := newPoolScopeEnv(t, map[string]any{"launcher_groups": []assistantwire.LauncherGroup{team, g1}}, nil)
	e.devs.quotaDocs = []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("direct-src", "codex", doc, time.Now(), false)}
	launchers := map[string][]proto.Launcher{
		"machine-a": {{Name: "codex", Source: "path"}},
		"machine-b": {
			{Name: "codex", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
			{Name: "sib-a", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
			{Name: "sib-b", BaseURL: "https://gw.example.com/v1", Source: "zshrc"},
		},
	}
	if err := e.st.PutSetting(t.Context(), models.LaunchersZshrcKey, launchers); err != nil {
		t.Fatal(err)
	}
	assertOmitted := func(label string, code int, body string) assistantwire.AdmissionView {
		t.Helper()
		var view assistantwire.AdmissionView
		if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil {
			t.Fatalf("%s = %d %s", label, code, body)
		}
		if len(view.QuotaConcurrency) != 0 || strings.Contains(body, "quota_concurrency") {
			t.Fatalf("%s unexpectedly reported diagnostic: %s", label, body)
		}
		return view
	}

	// Single conflicting sibling group omits the diagnostic.
	code, body := e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
	cur := assertOmitted("GET 2 groups", code, body)

	// Adding a second conflicting sibling group must still omit on both PUT and GET.
	cur.Settings.LauncherGroups = []assistantwire.LauncherGroup{team, g1, g2}
	putBody, err := json.Marshal(map[string]any{"expected_revision": cur.Revision, "settings": cur.Settings})
	if err != nil {
		t.Fatal(err)
	}
	putCode, putResp := e.callHTTP(http.MethodPut, "/api/v1/assistant/admission", string(putBody))
	cur = assertOmitted("PUT 3 groups sibling conflict", putCode, putResp)
	code, body = e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
	assertOmitted("GET 3 groups sibling conflict", code, body)

	// Removing sibling groups and introducing two conflicting usage gateway URLs must also omit on PUT and GET.
	e.devs.gatewayURLs = map[string]string{
		"gw-a": "https://gw.example.com",
		"gw-b": "https://gw.example.com/v1/responses",
	}
	cur.Settings.LauncherGroups = []assistantwire.LauncherGroup{team}
	putBody, err = json.Marshal(map[string]any{"expected_revision": cur.Revision, "settings": cur.Settings})
	if err != nil {
		t.Fatal(err)
	}
	putCode, putResp = e.callHTTP(http.MethodPut, "/api/v1/assistant/admission", string(putBody))
	assertOmitted("PUT two gateway URLs conflict", putCode, putResp)
	code, body = e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
	assertOmitted("GET two gateway URLs conflict", code, body)
}
