package models

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// teamChannel is a gateway added as a managed channel: Messages and Responses, a model of each family.
const teamChannel = `{"display_name":"Team Gateway","base_url":"https://gw.example.com","api_key":"` + fakeKey + `",
	"endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"}],"model_policy":{"mode":"passthrough"},
	"models":[{"canonical":"claude-opus-5-5"},{"canonical":"gpt-6.1-sol"}]}`

var (
	claudeHere = proto.Launcher{Name: "claude"}
	codexHere  = proto.Launcher{Name: "codex", Agent: "codex"}
)

// matrixService has the computer "server" with launchers on it and, with channel, the gateway "team".
func matrixService(t *testing.T, channel bool, launchers ...proto.Launcher) (*Component, *serviceHost) {
	t.Helper()
	s, f := scopeService(t)
	f.launcherList = launchers
	if err := s.host.Store().PutSetting(context.Background(), LaunchersZshrcKey, map[string][]proto.Launcher{"server": launchers}); err != nil {
		t.Fatal(err)
	}
	if channel {
		if code, raw := launcherCall(t, f, "PUT", "/api/v1/execution/channels/team", teamChannel); code != 200 {
			t.Fatal(code, raw)
		}
	}
	return s, f
}

// soloProvider is a provider saved for Claude Code alone, as every one was before channels.
func soloProvider(t *testing.T, s *Component) StoredLauncher {
	t.Helper()
	key, err := s.SealKey(fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	l := StoredLauncher{KeySealed: key, DisplayName: "Solo Gateway", Share: ShareAll, Created: time.Unix(1, 0).UTC(), Updated: time.Unix(2, 0).UTC()}
	l.ManagedLauncher = proto.ManagedLauncher{Name: "solo", BaseURL: "https://solo.example.com", Model: "claude-opus-5-5",
		Models: []proto.ProviderModel{{ID: "claude-opus-5-5"}}, Delivery: proto.DeliveryOnDemand}
	putLaunchers(t, s, l)
	return l
}

func pickedGateways(t *testing.T, f *serviceHost, purpose string) map[assistantwire.LauncherGatewayID]assistantwire.LauncherGateway {
	t.Helper()
	code, raw := launcherCall(t, f, "GET", "/api/v1/machines/server/launchers?purpose="+purpose, "")
	var out struct {
		Gateways []assistantwire.LauncherGateway `json:"gateways"`
	}
	if err := json.Unmarshal([]byte(raw), &out); code != 200 || err != nil {
		t.Fatal(code, raw)
	}
	got := map[assistantwire.LauncherGatewayID]assistantwire.LauncherGateway{}
	for _, g := range out.Gateways {
		got[g.ID] = g
	}
	return got
}

func rowOf(t *testing.T, g assistantwire.LauncherGateway, runtime string) assistantwire.GatewayHarness {
	t.Helper()
	i := slices.IndexFunc(g.Harnesses, func(h assistantwire.GatewayHarness) bool { return h.Runtime == runtime })
	if i < 0 {
		t.Fatalf("no row for %s in %+v", runtime, g)
	}
	return g.Harnesses[i]
}

// A channel's harnesses are the aliases it makes: nothing is turned on, and each row that can't run says why.
func TestMatrixOfAChannel(t *testing.T) {
	_, f := matrixService(t, true, claudeHere, codexHere)
	for _, purpose := range []string{"assistant", "agent.new"} {
		g := pickedGateways(t, f, purpose)["team"]
		if g.Name != "Team Gateway" || g.UseDays != 30 {
			t.Fatalf("%s: gateway %+v", purpose, g)
		}
		for runtime, own := range map[string]assistantwire.GatewayModelID{"claude": "claude-opus-5-5", "codex": "gpt-6.1-sol"} {
			row := rowOf(t, g, runtime)
			if row.State != assistantwire.HarnessReady || row.Launcher != "team-"+runtime || row.Reason != "" || len(row.Cells) != 2 {
				t.Errorf("%s: %s %+v", purpose, runtime, row)
			}
			for id, cell := range row.Cells {
				if ready := id == own; ready != (cell.State == assistantwire.HarnessReady) || ready == (cell.Reason != "") || cell.Model != string(id) {
					t.Errorf("%s: %s × %s: %+v", purpose, runtime, id, cell)
				}
			}
		}
		for _, runtime := range []string{"agy", "cursor"} { // no Gemini endpoint; its own account only
			if row := rowOf(t, g, runtime); row.State != assistantwire.HarnessUnavailable || row.Reason == "" || row.Launcher != "" || row.Cells != nil {
				t.Errorf("%s: %s %+v", purpose, runtime, row)
			}
		}
	}
}

// A computer without Codex says so for the whole row, and nothing runs instead.
func TestMatrixNamesWhatIsNotInstalled(t *testing.T) {
	_, f := matrixService(t, true, claudeHere)
	g := pickedGateways(t, f, "assistant")["team"]
	want := i18n.T(i18n.ZhHans, "assistant-models_launchers.harness_not_installed", i18n.Args{"harness": "Codex", "machine": "server"})
	if row := rowOf(t, g, "codex"); row.State != assistantwire.HarnessUnavailable || row.Reason != want || row.Cells != nil {
		t.Errorf("codex %+v, want %q", row, want)
	}
	if row := rowOf(t, g, "claude"); row.State != assistantwire.HarnessReady {
		t.Errorf("claude %+v", row)
	}
}

// What a cell names is what a conversation and a started Agent run.
func TestMatrixCellStartsItsHarness(t *testing.T) {
	s, f := matrixService(t, true, claudeHere, codexHere)
	ctx := context.Background()
	g := pickedGateways(t, f, "assistant")["team"]
	for runtime, model := range map[string]assistantwire.GatewayModelID{"claude": "claude-opus-5-5", "codex": "gpt-6.1-sol"} {
		row := rowOf(t, g, runtime)
		cell := row.Cells[model]
		params := map[string]any{"runtime": runtime, "channel": "team", "model": cell.Model}
		if err := s.ProjectStartSpec(ctx, "", params); err != nil || params["launcher"] != row.Launcher || params["agent_type"] != runtime || params["model"] != cell.Model {
			t.Errorf("agent %s: %v (%v)", runtime, params, err)
		}
		p, err := s.ProjectConversationStart(ctx, "", assistantwire.StartParams{Runtime: runtime, Channel: "team", Model: cell.Model})
		if err != nil || p.Launcher != row.Launcher || p.Runtime != runtime {
			t.Errorf("conversation %s: %+v (%v)", runtime, p, err)
		}
	}
}

// A provider saved for one harness stays as it is: its own harness can be picked, every other row says what to do, and
// reading the matrix writes nothing.
func TestMatrixOfAProviderForOneHarness(t *testing.T) {
	s, f := matrixService(t, false, claudeHere, codexHere)
	before := soloProvider(t, s)
	g := pickedGateways(t, f, "assistant")["solo"]
	if row := rowOf(t, g, "claude"); row.State != assistantwire.HarnessReady || row.Launcher != "solo" || row.Cells["claude-opus-5-5"].State != assistantwire.HarnessReady {
		t.Errorf("its own harness %+v", row)
	}
	want := i18n.T(i18n.ZhHans, "assistant-models_launchers.harness_single_engine", i18n.Args{"harness": "Codex", "gateway": "Solo Gateway", "own": "Claude Code"})
	if row := rowOf(t, g, "codex"); row.State != assistantwire.HarnessUnavailable || row.Reason != want || row.Launcher != "" || row.Cells != nil {
		t.Errorf("codex %+v, want %q", row, want)
	}
	var stored []StoredLauncher
	if _, err := s.host.Store().Setting(context.Background(), LaunchersManagedKey, &stored); err != nil || len(stored) != 1 || !reflect.DeepEqual(stored[0], before) {
		t.Errorf("the record changed (%v):\n%+v\n%+v", err, stored, before)
	}
	if v := s.ExecDecl(context.Background()).Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "solo"}, ""); !v.Blocked() {
		t.Error("Codex ran on a provider saved for Claude Code")
	}
}

func TestPickerGatewaysLeaveOutWhatHasNone(t *testing.T) {
	launcher := func(name, channel string, l proto.ManagedLauncher) StoredLauncher {
		l.Name = name
		return StoredLauncher{ManagedLauncher: l, ChannelAlias: channel}
	}
	const url = "https://gw.example.com"
	got := pickerGateways([]StoredLauncher{
		launcher("solo", "", proto.ManagedLauncher{BaseURL: url}),
		launcher("direct", "", proto.ManagedLauncher{BaseURL: url, Kind: "api"}),
		launcher("spare", "", proto.ManagedLauncher{BaseURL: url, Kind: proto.KindFallback}),
		launcher("own-cli", "", proto.ManagedLauncher{Local: true}),
		launcher("official", "", proto.ManagedLauncher{}),
		launcher("team-claude", "team", proto.ManagedLauncher{BaseURL: url}),
		launcher("team-codex", "team", proto.ManagedLauncher{BaseURL: url, Agent: "codex"}),
		launcher("team-api-messages", "team", proto.ManagedLauncher{BaseURL: url, Kind: "api"}),
	})
	var ids []string
	for _, g := range got {
		ids = append(ids, fmt.Sprint(g.id, g.own, g.members))
	}
	if want := []string{"soloclaudemap[claude:solo]", "teammap[claude:team-claude codex:team-codex]"}; !slices.Equal(ids, want) {
		t.Errorf("gateways %q, want %q", ids, want)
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

func TestMatrixCountsUses(t *testing.T) {
	s, f := matrixService(t, true, claudeHere, codexHere)
	for _, m := range pickedGateways(t, f, "assistant")["team"].Models {
		if m.Uses != nil {
			t.Errorf("a count nobody made reads as %d", *m.Uses)
		}
	}
	f.SetStore(usesStore{s.host.Store().(*platformtest.MemStore), []db.UsageSpan{{Model: "gpt-6.1-sol", Requests: 7}, {Model: "gpt-6.1-sol-high", Requests: 5}, {Requests: 9}}})
	g := pickedGateways(t, f, "assistant")["team"]
	uses := map[string]int64{}
	for _, m := range g.Models {
		if m.Uses == nil {
			t.Fatalf("column %+v", m)
		}
		uses[string(m.ID)] = *m.Uses
	}
	if want := map[string]int64{"claude-opus-5-5": 0, "gpt-6.1-sol": 12}; !reflect.DeepEqual(uses, want) || time.Since(g.UsesAt) > time.Minute {
		t.Errorf("columns %v at %v, want %v", uses, g.UsesAt, want)
	}
}

// A model the gateway said nothing about, and a computer that is offline, are unknown: never ready.
func TestMatrixNeverShowsUnknownAsReady(t *testing.T) {
	s, f := matrixService(t, true, claudeHere, codexHere)
	if c := rowOf(t, pickedGateways(t, f, "assistant")["team"], "claude").Cells["gpt-6.1-sol"]; c.State == assistantwire.HarnessReady || c.Reason == "" {
		t.Errorf("another family's model nobody vouched for: %+v", c)
	}
	f.devices = []assistantwire.Device{{ID: "server", Name: "Server"}}
	d := s.buildExecDecl(context.Background(), true, false, "", nil)
	spec, ok := d.specOfLauncher("team-claude", "", "")
	if why := unreadyWhy(d.Judge(spec, "server"), i18n.En); !ok || why == "" {
		t.Error("an offline computer reads as ready")
	}
}
