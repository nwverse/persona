package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchDecl is two Messages channels (one folding its effort into the model id), a Responses one and a Gemini one,
// each run by an alias per runtime that speaks it.
func switchDecl() models.ExecDecl {
	d := models.ExecDecl{Runtimes: models.MergeRuntimeCaps(models.BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	msgs := []proto.WireProtocol{proto.ProtocolAnthropicMessages}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Endpoints: msgs,
		Models: models.ChannelModels([]proto.ProviderModel{{ID: "g-high"}, {ID: "g-xhigh"}, {ID: "opus"}}, "")}
	d.Channels["gw2"] = proto.ChannelSupply{Name: "gw2", Kind: proto.ChannelManaged, Endpoints: msgs}
	d.Channels["oa"] = proto.ChannelSupply{Name: "oa", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIResponses}}
	d.Channels["gem"] = proto.ChannelSupply{Name: "gem", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolGeminiNative}}
	d.Aliases = []models.ExecAlias{
		{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		{Name: "gw2", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw2"}},
		{Name: "oa-codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "oa"}},
		{Name: "gem-agy", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "gem"}},
	}
	return d
}

func TestClassifySwitch(t *testing.T) {
	d := switchDecl()
	on := func(runtime, channel, model, effort string) models.ConversationExecution {
		return models.ConversationExecution{Machine: "m1", Runtime: runtime, Channel: channel, Model: model, Effort: effort}
	}
	cases := []struct {
		name          string
		before, after models.ConversationExecution
		want          proto.SwitchLevel
	}{
		// L0: the running Claude Code process takes the model (set_model) and the effort (apply_flag_settings)
		{"model on one channel", on("claude", "gw", "opus", ""), on("claude", "gw", "g", "high"), models.SwitchLive},
		{"effort carried as the model id's suffix", on("claude", "gw", "g", "high"), on("claude", "gw", "g", "xhigh"), models.SwitchLive},
		{"effort as the runtime's own", on("claude", "gw", "opus", "low"), on("claude", "gw", "opus", "high"), models.SwitchLive},
		{"a launcher pick and its spec", models.ConversationExecution{Machine: "m1", Launcher: "gw", Model: "opus"}, on("claude", "gw", "opus", "high"), models.SwitchLive},
		// L1: another channel of a protocol the runtime speaks, resumed on the same session
		{"channel of the same protocol", on("claude", "gw", "opus", ""), on("claude", "gw2", "opus", ""), models.SwitchResume},
		// Antigravity switches its model live but not its effort
		{"agy effort", on("agy", "gem", "x", "low"), on("agy", "gem", "x", "high"), models.SwitchResume},
		// L2: another runtime or computer, an external adapter, another permission mode, a target that does not run
		{"runtime", on("claude", "gw", "opus", ""), on("codex", "oa", "gpt", ""), models.SwitchHandoff},
		{"computer", on("claude", "gw", "opus", ""), models.ConversationExecution{Machine: "m2", Runtime: "claude", Channel: "gw", Model: "opus"}, models.SwitchHandoff},
		{"external adapter", on("claude", "gw", "opus", ""), models.ConversationExecution{Machine: "m1", Launcher: proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"}, models.SwitchHandoff},
		{"permission mode", on("claude", "gw", "opus", ""), models.ConversationExecution{Machine: "m1", Runtime: "claude", Channel: "gw", Model: "opus", PermissionMode: "plan"}, models.SwitchHandoff},
		{"a channel the runtime can't speak", on("claude", "gw", "opus", ""), on("claude", "oa", "opus", ""), models.SwitchHandoff},
	}
	for _, c := range cases {
		if got := d.ClassifySwitch(c.before, c.after); got != c.want {
			t.Errorf("%s: classifySwitch = %q, want %q", c.name, got, c.want)
		}
	}
	// a runtime that cannot resume on another channel hands the conversation off
	rc := d.Runtimes["claude"]
	rc.ResumeAcrossChannel = false
	d.Runtimes["claude"] = rc
	if got := d.ClassifySwitch(on("claude", "gw", "opus", ""), on("claude", "gw2", "opus", "")); got != models.SwitchHandoff {
		t.Fatalf("no resume across channels: %q", got)
	}
	// a runtime declared to switch nothing live restarts on the same session for a model change
	rc.LiveSwitch = nil
	d.Runtimes["claude"] = rc
	if got := d.ClassifySwitch(on("claude", "gw", "opus", ""), on("claude", "gw", "g", "high")); got != models.SwitchResume {
		t.Fatalf("no live switch: %q", got)
	}
}

// A session row records the wire model it ran ("g-xhigh"); the kept target names it canonically ("g" at xhigh): the
// fences that guard a switch read both as one execution.
func TestNormalExecutionReadsTheWireModelCanonically(t *testing.T) {
	d := switchDecl()
	row := d.NormalExecution(models.ConversationExecution{Machine: "m1", Launcher: "gw", Model: "g-xhigh"})
	kept := d.NormalExecution(models.ConversationExecution{Machine: "m1", Runtime: "claude", Channel: "gw", Launcher: "gw", Model: "g", Effort: "xhigh"})
	if !models.SameConversationExecution(row, kept) {
		t.Fatalf("row %+v != kept %+v", row, kept)
	}
}

// What a running process was started with is its process revision: a change of the model list alone keeps it (the
// node restarts nothing), a change of the key or address does not.
func TestProcRevIgnoresTheModelList(t *testing.T) {
	l := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example.com",
		Models: []proto.ProviderModel{{ID: "a"}}}, KeySealed: "k1"}
	l.Updated = time.Unix(1, 0)
	base := l.ProcRevFor(l.KeySealed)
	more := l
	more.Models, more.Updated = []proto.ProviderModel{{ID: "a"}, {ID: "b"}}, time.Unix(2, 0)
	if more.ProcRevFor(more.KeySealed) != base || more.SavedRev() == l.SavedRev() {
		t.Fatal("a model list change moved the process revision, or left the entry's")
	}
	rotated := l
	rotated.KeySealed = "k2"
	moved := l
	moved.BaseURL = "https://other.example.com"
	if rotated.ProcRevFor(rotated.KeySealed) == base || moved.ProcRevFor(moved.KeySealed) == base {
		t.Fatal("a key or address change kept the process revision")
	}
}

// A live switch or a resume keeps the epoch it ran on; a handoff, and an item saved before levels, begins the next one:
// the limit fallback's return and its ownership check read the epoch a switch left this way.
func TestEpochAfterFollowsTheLevel(t *testing.T) {
	for level, want := range map[proto.SwitchLevel]int64{models.SwitchLive: 4, models.SwitchResume: 4, models.SwitchHandoff: 5, "": 5} {
		if got := (conversationSwitchItem{ExpectedEpoch: 4, Level: level}).epochAfter(); got != want {
			t.Errorf("level %q: epochAfter = %d, want %d", level, got, want)
		}
	}
	st := &conversationSwitchState{Batches: []conversationSwitchBatch{{ID: "f", Fallback: &conversationSwitchFallback{},
		Items: []conversationSwitchItem{{ExpectedEpoch: 4, Level: models.SwitchResume, Outcome: conversationSwitchSwitched}}}}}
	if !limitFallbackOwnsEpoch(st, "f", 4) || limitFallbackOwnsEpoch(st, "f", 5) {
		t.Fatal("a resumed fallback does not own the epoch it kept")
	}
}

// Hub classifySwitch must agree with the node's private-profile boundary for Claude Code: managed API-key channels
// resume across channels, while leaving a managed private profile for native/shell or touching an OAuth-only managed
// profile hands off cleanly instead of saving a pick that later fails with HTTP 409 on send.
func TestClassifySwitchClaudeManagedProfileIsolation(t *testing.T) {
	d := switchDecl()
	native := proto.NativeChannel("claude")
	shell := proto.ShellChannel("myclaude")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "claude"}
	d.Channels[shell] = proto.ChannelSupply{Name: shell, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	d.Channels["gw-oauth"] = proto.ChannelSupply{Name: "gw-oauth", Kind: proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}}
	d.Aliases = append(d.Aliases,
		models.ExecAlias{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: native}},
		models.ExecAlias{Name: "myclaude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: shell}},
		models.ExecAlias{Name: "gw-oauth", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw-oauth"}},
	)
	d.ClaudeOAuthManaged = map[string]bool{"gw-oauth": true}
	on := func(ch string) models.ConversationExecution {
		return models.ConversationExecution{Machine: "m1", Runtime: "claude", Channel: ch, Model: "opus"}
	}
	cases := []struct {
		name     string
		from, to string
		want     proto.SwitchLevel
	}{
		{"managed api-key to managed api-key", "gw", "gw2", models.SwitchResume},
		{"managed api-key to native claude", "gw", native, models.SwitchHandoff},
		{"managed api-key to shell launcher", "gw", shell, models.SwitchHandoff},
		{"native claude to managed api-key", native, "gw", models.SwitchResume},
		{"managed api-key to managed oauth", "gw", "gw-oauth", models.SwitchHandoff},
		{"managed oauth to managed api-key", "gw-oauth", "gw", models.SwitchHandoff},
	}
	for _, tc := range cases {
		if got := d.ClassifySwitch(on(tc.from), on(tc.to)); got != tc.want {
			t.Errorf("%s: classifySwitch = %q, want %q", tc.name, got, tc.want)
		}
	}
}
