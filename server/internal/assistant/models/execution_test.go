package models

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEffortClampedAndSuffixFolded(t *testing.T) {
	d := testDecl()
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1", Effort: "max"}, "")
	if v.Level() != proto.CombinationNotice || v.WireEffort != "high" || !slices.Contains(reasonCodes(v), proto.ReasonEffortClamped) {
		t.Fatalf("clamp = %+v", v)
	}
	if got := ClampEffort("medium", []string{"high", "max"}); got != "high" {
		t.Fatalf("clamp below the weakest = %q", got)
	}
	modelList := ChannelModels([]proto.ProviderModel{{ID: "m"}, {ID: "m-high"}, {ID: "m-low"}, {ID: "solo-high"}}, proto.ProtocolOpenAIChat)
	if len(modelList) != 2 || modelList[0].Canonical != "m" || !slices.Equal(modelList[0].Efforts, []string{"low", "high"}) ||
		len(modelList[0].Edges) != 1 || modelList[0].Edges[0].EffortVia != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", modelList)
	}
	if modelList[1].Canonical != "solo-high" {
		t.Fatalf("an id whose base is not listed is a model of its own: %+v", modelList[1])
	}
	ch := proto.ChannelSupply{Name: "s", Kind: proto.ChannelManaged, Runtime: "pi",
		Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIChat}, Models: modelList}
	d.Channels["s"] = ch
	d.Runtimes["pi"] = proto.RuntimeCapability{Runtime: "pi", Protocols: []proto.WireProtocol{proto.ProtocolOpenAIChat}}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "s-pi", Spec: proto.ExecutionSpec{Runtime: "pi", Channel: "s"}})
	v = d.Judge(proto.ExecutionSpec{Runtime: "pi", Channel: "s", Model: "m-high"}, "")
	if v.Blocked() || v.Spec.Model != "m" || v.Spec.Effort != "high" || v.WireModel != "m-high" {
		t.Fatalf("suffix model = %+v", v)
	}
}

// A Claude model no one gave thinking levels (a gateway's list, a launcher set up only through its env, whose alias
// names the model) is offered at every level the catalog knows for it, in any spelling, rather than once at its
// default: the model panel offered Opus 5.5 at "Automatic" alone. A model the catalog does not know, one that takes no
// level, a launcher that names no model and a runtime that takes no level are judged once, as before.
func TestVerdictsOfferTheCatalogsLevelsForAModelWithoutItsOwn(t *testing.T) {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	messages := []proto.WireProtocol{proto.ProtocolAnthropicMessages}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude", Endpoints: messages,
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5[1m]", Name: "Opus 5.5"},
			{Canonical: "vendor/claude-opus-5-5-20261101"},
			{Canonical: "relay-large", DefaultEffort: "high"},
			{Canonical: "claude-opus-5", EffortWire: &proto.EffortWire{Via: proto.EffortNone}},
		}}
	d.Channels["omp-gw"] = proto.ChannelSupply{Name: "omp-gw", Kind: proto.ChannelManaged, Runtime: "omp", Endpoints: messages,
		Models: []proto.ChannelModel{{Canonical: "claude-opus-5-5"}}}
	for _, name := range []string{"shell:work", "shell:plain"} {
		d.Channels[name] = proto.ChannelSupply{Name: name, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	}
	d.Machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude", "omp"},
		Channels: []string{"gw", "omp-gw", "shell:work", "shell:plain"}}
	d.Aliases = []ExecAlias{
		{Name: "work", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:work", Model: "claude-opus-5-5[1m]"}},
		{Name: "plain", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:plain"}},
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)

	got := map[string][]string{}
	for _, v := range d.Verdicts("m1", i18n.Lang("en")) {
		if !v.Recommended {
			t.Fatalf("not recommended: %+v", v)
		}
		key := v.Spec.Channel + " " + v.Spec.Model
		got[key] = append(got[key], v.Spec.Effort)
	}
	all := []string{"low", "medium", "high", "xhigh", "max"}
	for key, want := range map[string][]string{
		"gw claude-opus-5-5[1m]":             all,
		"gw vendor/claude-opus-5-5-20261101": all,
		"shell:work claude-opus-5-5[1m]":     all,
		"gw relay-large":                     {"high"},
		"gw claude-opus-5":                   {""},
		"omp-gw claude-opus-5-5":             {""},
		"shell:plain ":                       {""},
	} {
		if !slices.Equal(got[key], want) {
			t.Errorf("%s: efforts %q, want %q", key, got[key], want)
		}
	}
}

// A spec keeps its canonical model in every record; the upstream's id (an effort carried as its suffix) and the alias
// are made only where a turn goes out to a computer, beside the spec as "exec".
func TestSpecGoesOutAsExecTurn(t *testing.T) {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["ag"] = proto.ChannelSupply{Name: "ag", Kind: proto.ChannelManaged,
		Endpoints:   []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{{Canonical: "gemini-4-neon", Efforts: []string{"high", "xhigh"},
			EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix}}}}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	d.Aliases = []ExecAlias{{Name: "ag", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}}}
	p, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon-xhigh"}, "")
	if err != nil || p.Spec.Model != "gemini-4-neon" || p.Spec.Effort != "xhigh" || p.Launcher != "ag" {
		t.Fatalf("projected = %+v %v", p, err)
	}
	out, ok := d.ExecTurnOf(p.Spec)
	if !ok || out.Launcher != "ag" || !out.Folded || out.Turn.WireModel != "gemini-4-neon-xhigh" || out.Turn.WireEffort != "" ||
		out.Turn.Spec != (proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"}) {
		t.Fatalf("exec turn = %+v %v", out, ok)
	}
	if _, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "codex", Channel: "ag"}, ""); err == nil {
		t.Fatal("codex has no protocol on ag, yet projected")
	}
	if _, ok := d.ExecTurnOf(proto.ExecutionSpec{Model: "m"}); ok {
		t.Fatal("a pick without a spec went out as one")
	}
	// No alias runs the pair: nothing to start it with on a computer.
	d.Aliases = nil
	if _, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}, ""); err == nil {
		t.Fatal("a pair no alias runs was projected")
	}
}

// The channels' sealed fields, and those of the ledger that keeps their earlier versions, are re-sealed by the key
// rotation.
func TestTheChannelsSealedFieldsAreReSealed(t *testing.T) {
	for key, typ := range map[string]reflect.Type{ExecChannelsKey: reflect.TypeOf(StoredChannel{}),
		ExecChannelLedgerKey: reflect.TypeOf(ledgerChannel{}), ExecChannelLedgerLaunchersKey: reflect.TypeOf(ledgerLauncher{})} {
		i := slices.IndexFunc(db.SealedSettings(), func(s db.SealedSetting) bool { return s.Key == key })
		if i < 0 || !db.SealedSettings()[i].List {
			t.Fatalf("%s is not a list in db.SealedSettings", key)
		}
		sealed := sealedJSONFields(typ)
		if len(sealed) == 0 {
			t.Fatalf("no sealed field found in %s", typ)
		}
		for _, name := range sealed {
			if !slices.Contains(db.SealedSettings()[i].Fields, name) {
				t.Errorf("%s's %s is sealed and not re-sealed by the key rotation", typ, name)
			}
		}
	}
	if got := PersistedLaunchers(nil); got == nil {
		t.Fatal("persistedLaunchers(nil) must store an empty list, not null")
	}
}
