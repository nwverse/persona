package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// harnessGateway is a fake gateway: report off answers its capability report 404, responses is /v1/responses' status
// for an empty request.
type harnessGateway struct {
	report    bool
	responses int
	gemini    bool
	paths     []string
}

func (g *harnessGateway) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.paths = append(g.paths, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer "+fakeKey && r.Header.Get("x-api-key") != fakeKey {
			t.Errorf("%s without the saved key", r.URL.Path)
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"claude-opus-5-5"},{"id":"gpt-6.1-sol"},{"id":"gpt-6-luna"},{"id":"gemini-4-neon"}]}`)
		case "/v1/model-capabilities":
			if !g.report {
				w.WriteHeader(404)
				return
			}
			fmt.Fprint(w, `{"data":[{"model_id":"claude-opus-5-5","protocols":["responses","messages"]},{"model_id":"gpt-6.1-sol","protocols":["responses"]},
				{"model_id":"gpt-6-luna","protocols":["chat_completions"]}]}`)
		case "/v1beta/models":
			if !g.gemini {
				w.WriteHeader(404)
				return
			}
			fmt.Fprint(w, `{"models":[{"name":"models/gemini-4-neon","displayName":"Gemini 4 Neon","supportedGenerationMethods":["generateContent"]},{"name":"models/embed-1","supportedGenerationMethods":["embedContent"]}]}`)
		case "/v1/responses":
			w.WriteHeader(g.responses)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// harnessService has one Claude Code launcher on the fake gateway, as saved before harnesses existed.
func harnessService(t *testing.T, g *harnessGateway) (*Component, *serviceHost, StoredLauncher) {
	t.Helper()
	s, f := scopeService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "codex", Agent: "codex"}}
	key, err := s.SealKey(fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := s.SealKey("TEAM=one")
	l := StoredLauncher{KeySealed: key, EnvSealed: env, DisplayName: "Team Gateway", Share: ShareAll,
		Created: time.Unix(1, 0).UTC(), Updated: time.Unix(2, 0).UTC()}
	l.ManagedLauncher = proto.ManagedLauncher{Name: "team", BaseURL: g.serve(t), Model: "claude-opus-5-5", TimeoutMS: 9000,
		Models: []proto.ProviderModel{{ID: "claude-opus-5-5"}}, Delivery: proto.DeliveryOnDemand}
	putLaunchers(t, s, l)
	return s, f, l
}

func putHarnesses(t *testing.T, f *serviceHost, body string) (int, string) {
	t.Helper()
	return launcherCall(t, f, "PUT", "/api/v1/launchers/team/harnesses", body)
}

const codexOn = `{"harnesses":[{"runtime":"codex"}]}`

func named(t *testing.T, s *Component, name string) StoredLauncher {
	t.Helper()
	l, ok := s.ManagedNamed(context.Background(), name)
	if !ok {
		t.Fatalf("no launcher %s", name)
	}
	return l
}

func TestHarnessSharesTheGatewayAndLeavesClaudeAsItWas(t *testing.T) {
	g := &harnessGateway{report: true}
	s, f, before := harnessService(t, g)
	ctx := context.Background()
	rev, proc := before.SavedRev(), before.ProcRevFor(before.KeySealed)
	code, raw := putHarnesses(t, f, codexOn)
	if code != 200 || strings.Contains(raw, fakeKey) {
		t.Fatal(code, raw)
	}
	claude, codex := named(t, s, "team"), named(t, s, "team-codex")
	if claude.SavedRev() != rev || claude.ProcRevFor(claude.KeySealed) != proc {
		t.Error("turning Codex on changed what Claude Code was started with")
	}
	claude.Harnesses = nil
	if !reflect.DeepEqual(claude, before) {
		t.Errorf("the launcher changed:\n%+v\n%+v", claude, before)
	}
	opened, err := s.openFor(ctx, codex, nil, "server")
	if err != nil || opened.APIKey != fakeKey || opened.BaseURL != before.BaseURL+"/v1" || opened.AgentType() != "codex" || opened.Model != "gpt-6.1-sol" {
		t.Fatalf("codex gets %s %s %s (%v)", opened.AgentType(), opened.BaseURL, opened.Model, err)
	}
	// only the family Codex runs, and only what the report serves over Responses
	if len(codex.Models) != 1 || codex.Models[0].ID != "gpt-6.1-sol" {
		t.Errorf("models %+v", codex.Models)
	}
	for _, p := range g.paths {
		if strings.HasPrefix(p, "POST") {
			t.Errorf("asked %s: a check must run no model", p)
		}
	}
	// stored once: no second record, so no second key
	var stored []StoredLauncher
	if _, err := s.host.Store().Setting(ctx, LaunchersManagedKey, &stored); err != nil || len(stored) != 1 {
		t.Fatalf("stored %d (%v)", len(stored), err)
	}
	// off again: gone, and Claude Code still as it was
	if code, raw := putHarnesses(t, f, `{"harnesses":[]}`); code != 200 {
		t.Fatal(code, raw)
	}
	if _, ok := s.ManagedNamed(ctx, "team-codex"); ok || !reflect.DeepEqual(named(t, s, "team"), before) {
		t.Error("turning it off did not restore the launcher")
	}
}

func TestHarnessRefusedInPlainWordsAndNothingSaved(t *testing.T) {
	for name, tc := range map[string]struct {
		g    harnessGateway
		body string
		key  string
	}{
		"no responses endpoint": {harnessGateway{responses: 404}, codexOn, "err_harness_protocol"},
		"key refused":           {harnessGateway{responses: 401}, codexOn, "err_harness_key"},
		"server trouble":        {harnessGateway{responses: 503}, codexOn, "err_harness_unconfirmed"},
		"unknown to check":      {harnessGateway{report: true}, `{"harnesses":[{"runtime":"agy"}]}`, "err_harness_protocol"},
		"cursor":                {harnessGateway{report: true}, `{"harnesses":[{"runtime":"cursor"}]}`, "err_harness_unsupported"},
		"model not served":      {harnessGateway{report: true}, `{"harnesses":[{"runtime":"codex","model":"claude-opus-5-5"}]}`, "err_harness_model"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, before := harnessService(t, &tc.g)
			code, raw := putHarnesses(t, f, tc.body)
			want := i18n.T(i18n.ZhHans, "assistant-models_launchers."+tc.key, i18n.Args{"harness": channelRuntimeTitle(strings.Split(tc.body, `"`)[5]),
				"gateway": "Team Gateway", "model": "claude-opus-5-5"})
			var out struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal([]byte(raw), &out)
			if code != 400 || !strings.Contains(out.Error, want) || strings.Contains(raw, fakeKey) {
				t.Errorf("%d %s, want %q", code, raw, want)
			}
			if !reflect.DeepEqual(named(t, s, "team"), before) {
				t.Error("a refused change was saved")
			}
		})
	}
	// with no report, an endpoint that refuses an empty request is there
	s, f, _ := harnessService(t, &harnessGateway{responses: 400})
	if code, raw := putHarnesses(t, f, codexOn); code != 200 || len(named(t, s, "team-codex").Models) != 2 {
		t.Fatal(code, raw)
	}
}

// harnessPicker is the assistant picker's gateway on a computer that has launchers, by runtime.
func harnessPicker(t *testing.T, on bool, launchers ...proto.Launcher) map[string]assistantwire.GatewayHarness {
	t.Helper()
	s, f, _ := harnessService(t, &harnessGateway{report: true})
	f.launcherList = launchers
	if err := s.host.Store().PutSetting(context.Background(), LaunchersZshrcKey, map[string][]proto.Launcher{"server": launchers}); err != nil {
		t.Fatal(err)
	}
	if on {
		if code, raw := putHarnesses(t, f, codexOn); code != 200 {
			t.Fatal(code, raw)
		}
	}
	code, raw := launcherCall(t, f, "GET", "/api/v1/machines/server/launchers?purpose=assistant", "")
	var out struct {
		Gateways []assistantwire.LauncherGateway `json:"gateways"`
	}
	if err := json.Unmarshal([]byte(raw), &out); code != 200 || err != nil {
		t.Fatal(code, raw)
	}
	got := map[string]assistantwire.GatewayHarness{}
	for _, g := range out.Gateways {
		if g.ID != "team" || g.Name != "Team Gateway" {
			t.Errorf("gateway %+v", g)
		}
		for _, h := range g.Harnesses {
			got[h.Runtime] = h
		}
	}
	return got
}

func TestHarnessPickerGroupsAndSaysWhy(t *testing.T) {
	claude, codex := proto.Launcher{Name: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"}
	if got := harnessPicker(t, false, claude, codex); len(got) != 0 {
		t.Fatalf("a gateway with one harness is listed as before, got %+v", got)
	}
	got := harnessPicker(t, true, claude, codex)
	if h := got["claude"]; h.Launcher != "team" || h.State != assistantwire.HarnessReady {
		t.Errorf("claude %+v", h)
	}
	if h := got["codex"]; h.Launcher != "team-codex" || h.State != assistantwire.HarnessReady {
		t.Errorf("codex %+v", h)
	}
	if h := got["omp"]; h.State != assistantwire.HarnessOff || h.Reason == "" {
		t.Errorf("omp %+v", h)
	}
	if h := got["agy"]; h.State != assistantwire.HarnessOff || h.Reason == "" {
		t.Errorf("agy %+v", h)
	}
	if h := got["cursor"]; h.State != assistantwire.HarnessUnavailable || h.Reason == "" || h.Cells != nil {
		t.Errorf("cursor %+v", h)
	}
	// a computer without Codex says so, and nothing runs instead
	got = harnessPicker(t, true, claude)
	if h := got["codex"]; h.State != assistantwire.HarnessUnavailable || h.Reason != i18n.T(i18n.ZhHans, "assistant-models_launchers.harness_not_installed", i18n.Args{"harness": "Codex", "machine": "server"}) {
		t.Errorf("codex on a computer without it %+v", h)
	}
	if h := got["claude"]; h.State != assistantwire.HarnessReady {
		t.Errorf("claude there %+v", h)
	}
}

// A conversation, a started Agent, a saved role and a fallback candidate all name the launcher or the route; each
// runs the harness chosen, on that harness's models.
func TestHarnessRoutesStartOnTheChosenHarness(t *testing.T) {
	s, f, _ := harnessService(t, &harnessGateway{report: true})
	if code, raw := putHarnesses(t, f, codexOn); code != 200 {
		t.Fatal(code, raw)
	}
	ctx := context.Background()
	for launcher, runtime := range map[string]string{"team": "claude", "team-codex": "codex"} {
		params := map[string]any{"runtime": runtime, "channel": launcher}
		if err := s.ProjectStartSpec(ctx, "", params); err != nil || params["launcher"] != launcher || params["agent_type"] != runtime {
			t.Errorf("agent %s: %v (%v)", launcher, params, err)
		}
		p, err := s.ProjectConversationStart(ctx, "", assistantwire.StartParams{Runtime: runtime, Channel: launcher})
		if err != nil || p.Launcher != launcher || p.Runtime != runtime {
			t.Errorf("conversation %s: %+v (%v)", launcher, p, err)
		}
		d := s.ExecDecl(ctx)
		if spec, ok := d.specOfLauncher(launcher, "", ""); !ok || spec.Runtime != runtime {
			t.Errorf("role %s: %+v", launcher, spec)
		}
		list := s.ReprojectCandidates(ctx, []TierCandidate{{Launcher: launcher}})
		if len(list) != 1 || list[0].Launcher != launcher {
			t.Errorf("fallback %s: %+v", launcher, list)
		}
	}
	d := s.ExecDecl(ctx)
	if v := d.Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "team"}, ""); !v.Blocked() {
		t.Error("Codex ran on Claude Code's launcher")
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "team-codex", Model: "claude-opus-5-5"}, ""); !v.Blocked() {
		t.Error("Codex took a model it can't use")
	}
	level := d.ClassifySwitch(ConversationExecution{Runtime: "claude", Channel: "team"}, ConversationExecution{Runtime: "codex", Channel: "team-codex"})
	if level != proto.SwitchHandoff {
		t.Errorf("a harness change is %s, want a handoff", level)
	}
}

func TestHarnessListsOnlyItsModels(t *testing.T) {
	s, f, _ := harnessService(t, &harnessGateway{report: true})
	if code, raw := putHarnesses(t, f, codexOn); code != 200 {
		t.Fatal(code, raw)
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "gpt-6-luna", Default: true}, {ID: "gpt-6.1-sol"}, {ID: "claude-opus-5-5"}}}, nil
	})
	res, err := s.AskLauncherModels(context.Background(), "server", "team-codex", false)
	var ids []string
	for _, m := range res.Models {
		if m.ID != "default" {
			ids = append(ids, m.ID)
		}
	}
	if err != nil || !slices.Equal(ids, []string{"gpt-6.1-sol"}) {
		t.Errorf("%v (%v)", ids, err)
	}
}

func TestHarnessKeepsItsLauncherRules(t *testing.T) {
	s, f, _ := harnessService(t, &harnessGateway{report: true})
	if code, raw := putHarnesses(t, f, codexOn); code != 200 {
		t.Fatal(code, raw)
	}
	if code, raw := launcherCall(t, f, "DELETE", "/api/v1/launchers/team-codex", ""); code != 400 || !strings.Contains(raw, "team") {
		t.Errorf("a harness deleted on its own: %d %s", code, raw)
	}
	// a computer's own key for the gateway is that computer's for every harness of it
	own, _ := s.SealKey("own-" + fakeKey)
	keys := []MachineKey{{Launcher: "team", Machine: "mac", KeySealed: own}}
	if got := s.keySealedFor(named(t, s, "team-codex"), keys, "mac"); got != own {
		t.Error("the harness does not use the computer's own key")
	}
	if code, raw := launcherCall(t, f, "DELETE", "/api/v1/launchers/team", ""); code != 200 {
		t.Fatal(code, raw)
	}
	if n := len(s.StoredLaunchers(context.Background())); n != 0 {
		t.Errorf("%d launchers left", n)
	}
}

func TestHarnessBase(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://gw.example.com":        {"https://gw.example.com", "https://gw.example.com/v1"},
		"https://gw.example.com/v1/":    {"https://gw.example.com", "https://gw.example.com/v1"},
		"https://gw.example.com/a/v1":   {"https://gw.example.com/a", "https://gw.example.com/a/v1"},
		"https://gw.example.com/api/xy": {"https://gw.example.com/api/xy", "https://gw.example.com/api/xy/v1"},
		"":                              {"", ""},
	} {
		if got := [2]string{harnessBase("claude", in), harnessBase("codex", in)}; got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// usesStore counts requests by model.
type usesStore struct {
	*platformtest.MemStore
	spans []db.UsageSpan
}

func (s usesStore) UsageSpans(_ context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error) {
	if by != db.UsageByModel || bounds[1].Sub(bounds[0]) < 29*24*time.Hour {
		return nil, fmt.Errorf("asked %v by %v", bounds, by)
	}
	return s.spans, nil
}

func pickerGateway(t *testing.T, f *serviceHost, query string) assistantwire.LauncherGateway {
	t.Helper()
	code, raw := launcherCall(t, f, "GET", "/api/v1/machines/server/launchers?purpose=assistant"+query, "")
	var out struct {
		Gateways []assistantwire.LauncherGateway `json:"gateways"`
	}
	if err := json.Unmarshal([]byte(raw), &out); code != 200 || err != nil || len(out.Gateways) != 1 {
		t.Fatal(code, raw)
	}
	return out.Gateways[0]
}

// syncedGateway syncs the computer's launchers, as its connection and a manual refresh do, until the picker shows want:
// a refresh asked for while another runs in the background is left to the next one.
func syncedGateway(t *testing.T, s *Component, f *serviceHost, want func(assistantwire.LauncherGateway) bool) (g assistantwire.LauncherGateway) {
	t.Helper()
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for {
		s.RefreshZshrcLaunchers(context.Background())
		if g = pickerGateway(t, f, ""); want(g) {
			return g
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("the picker did not show the synced launchers: %+v", g)
		}
	}
}

func rowOf(g assistantwire.LauncherGateway, runtime string) assistantwire.GatewayHarness {
	i := slices.IndexFunc(g.Harnesses, func(h assistantwire.GatewayHarness) bool { return h.Runtime == runtime })
	return g.Harnesses[i]
}

func TestMatrixJudgesEveryCell(t *testing.T) {
	s, f, _ := harnessService(t, &harnessGateway{report: true, gemini: true})
	f.SetStore(usesStore{s.host.Store().(*platformtest.MemStore), []db.UsageSpan{{Model: "gpt-6.1-sol", Requests: 7}, {Model: "gpt-6.1-sol-high", Requests: 5}, {Requests: 9}}})
	if code, raw := putHarnesses(t, f, `{"harnesses":[{"runtime":"codex"},{"runtime":"agy"}]}`); code != 200 {
		t.Fatal(code, raw)
	}
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "codex", Agent: "codex"}, {Name: "agy", Agent: "agy"}}
	f.mu.Unlock()
	g := syncedGateway(t, s, f, func(g assistantwire.LauncherGateway) bool {
		return rowOf(g, "codex").State == assistantwire.HarnessReady
	})
	uses := map[string]int64{}
	for _, m := range g.Models {
		if m.Uses == nil || m.AAIndex != nil {
			t.Fatalf("column %+v", m)
		}
		uses[string(m.ID)] = *m.Uses
	}
	if want := map[string]int64{"claude-opus-5-5": 0, "gpt-6.1-sol": 12, "gemini-4-neon": 0}; !reflect.DeepEqual(uses, want) || g.UseDays != 30 || time.Since(g.UsesAt) > time.Minute {
		t.Errorf("columns %v", uses)
	}
	for runtime, own := range map[string]string{"claude": "claude-opus-5-5", "codex": "gpt-6.1-sol"} {
		row := rowOf(g, runtime)
		for id, cell := range row.Cells {
			if ready := string(id) == own; ready != (cell.State == assistantwire.HarnessReady) || ready == (cell.Reason != "") {
				t.Errorf("%s × %s: %+v", runtime, id, cell)
			}
		}
		if len(row.Cells) != 3 {
			t.Errorf("%s has %d cells", runtime, len(row.Cells))
		}
	}
	// Codex goes from the computer: the next read says so for the whole row, and Claude Code stays
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	f.mu.Unlock()
	g = syncedGateway(t, s, f, func(g assistantwire.LauncherGateway) bool {
		return rowOf(g, "codex").State == assistantwire.HarnessUnavailable
	})
	if h := rowOf(g, "codex"); h.State != assistantwire.HarnessUnavailable || h.Reason == "" || h.Cells != nil {
		t.Errorf("codex removed from the computer: %+v", h)
	}
	if h := rowOf(g, "claude"); h.State != assistantwire.HarnessReady {
		t.Errorf("claude %+v", h)
	}
}

func TestMatrixNeverShowsUnknownAsReady(t *testing.T) {
	s, f := scopeService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "codex", Agent: "codex"}}
	key, _ := s.SealKey(fakeKey)
	l := StoredLauncher{KeySealed: key, Harnesses: []launcherHarness{{Runtime: "codex", Name: "team-codex", Model: "gpt-6.1-sol", Models: []proto.ProviderModel{{ID: "gpt-6.1-sol"}}}}}
	l.ManagedLauncher = proto.ManagedLauncher{Name: "team", BaseURL: "https://gw.example.com", Model: "claude-opus-5-5"} // lists no models
	putLaunchers(t, s, l)
	g := pickerGateway(t, f, "&refresh=1")
	if c := rowOf(g, "claude").Cells["gpt-6.1-sol"]; c.State != assistantwire.HarnessUnknown || c.Reason == "" {
		t.Errorf("a model the gateway said nothing about for Claude Code: %+v", c)
	}
	// a computer that is offline: nothing is known to run
	f.devices = []assistantwire.Device{{ID: "server", Name: "Server"}}
	d := s.buildExecDecl(context.Background(), true, false, "", nil)
	row := assistantwire.GatewayHarness{Runtime: "claude", Launcher: "team"}
	spec, _ := d.specOfLauncher(row.Launcher, "", "")
	if why := unreadyWhy(d.Judge(spec, "server"), i18n.En); why == "" {
		t.Error("an offline computer reads as ready")
	}
}
