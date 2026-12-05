//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCheckExecutionChannelsDetectsPickerExecutionMismatch(t *testing.T) {
	// 1. Exact bug class: picker offers built-in "claude", execution catalog has native:claude on another
	// computer, but this computer's readiness lacks native:claude -> judge returns reason_channel_not_ready.
	d := models.ExecDecl{
		Runtimes: models.MergeRuntimeCaps(models.BuiltinRuntimeCaps(), nil),
		Channels: map[string]proto.ChannelSupply{
			proto.NativeChannel("claude"): {Name: proto.NativeChannel("claude"), Kind: proto.ChannelNative, Runtime: "claude"},
			proto.ShellChannel("work"):    {Name: proto.ShellChannel("work"), Kind: proto.ChannelExternalShell, Runtime: "claude"},
		},
		Machines: map[string]proto.MachineReadiness{
			"box": {
				Machine:  "box",
				Name:     "Workstation",
				Online:   true,
				Known:    true,
				Runtimes: []string{"claude"},
				Channels: []string{proto.ShellChannel("work")},
			},
		},
		Aliases: []models.ExecAlias{
			{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}},
			{Name: "work", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("work")}},
		},
	}
	d.Channels = models.RunnableRuntimes(d.Channels, d.Runtimes)

	picker := []proto.Launcher{
		{Name: "work", Source: "zshrc", BaseURL: "https://gw.example.com"},
		{Name: "claude", Source: "builtin", DisplayName: "Claude Code"},
	}

	for _, tc := range []struct {
		lang       i18n.Lang
		wantDetail string
		wantHint   string
	}{
		{i18n.En, "claude", "Model Settings"},
		{i18n.ZhHans, "claude", "模型设置"},
		{i18n.Ja, "claude", "モデル設定"},
	} {
		chk := models.CheckExecutionChannels(d, "box", picker, tc.lang)
		if chk.Name != models.DoctorExecutionChannelsCheck || chk.Status != devicewire.DoctorStatusWarn || chk.State != devicewire.DoctorStateNone {
			t.Fatalf("%s: check = %+v, want warn with empty state", tc.lang, chk)
		}
		if !strings.Contains(chk.Detail, tc.wantDetail) || !strings.Contains(chk.Hint, tc.wantHint) || !strings.Contains(chk.Hint, "claude") {
			t.Fatalf("%s: detail=%q hint=%q", tc.lang, chk.Detail, chk.Hint)
		}
		if len(chk.Items) != 1 || !strings.Contains(chk.Items[0], "claude") {
			t.Fatalf("%s: items = %v", tc.lang, chk.Items)
		}
	}

	// 2. Missing alias altogether (picker offers a launcher that execDecl does not declare at all).
	chkNoAlias := models.CheckExecutionChannels(d, "box", []proto.Launcher{
		{Name: "work", Source: "zshrc"},
		{Name: "unmapped", Source: "zshrc"},
	}, i18n.En)
	if chkNoAlias.Status != devicewire.DoctorStatusWarn || len(chkNoAlias.Items) != 1 || !strings.Contains(chkNoAlias.Items[0], "unmapped") {
		t.Fatalf("missing alias check = %+v", chkNoAlias)
	}

	// 3. Managed channel scoped to this computer whose second runtime is not installed yet is NOT a mismatch.
	d.Channels["gw"] = proto.ChannelSupply{
		Name:      "gw",
		Kind:      proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages, proto.ProtocolOpenAIResponses},
	}
	d.Channels = models.RunnableRuntimes(d.Channels, d.Runtimes)
	d.Aliases = append(d.Aliases,
		models.ExecAlias{Name: "gw-claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		models.ExecAlias{Name: "gw-codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}},
	)
	mr := d.Machines["box"]
	mr.Channels = append(mr.Channels, "gw")
	d.Machines["box"] = mr

	chkManagedOK := models.CheckExecutionChannels(d, "box", []proto.Launcher{
		{Name: "work", Source: "zshrc"},
		{Name: "gw-claude", Source: "persona", Agent: "claude"},
		{Name: "gw-codex", Source: "persona", Agent: "codex"},
		{Name: "ext:custom", Source: proto.ExternalLauncherSource},
	}, i18n.En)
	if chkManagedOK.Status != devicewire.DoctorStatusOK || len(chkManagedOK.Items) != 0 {
		t.Fatalf("managed missing-runtime / external check = %+v, want ok", chkManagedOK)
	}

	// 4. Managed launcher offered in picker while out of scope in execution layer IS flagged.
	mr.Channels = []string{proto.ShellChannel("work")}
	d.Machines["box"] = mr
	chkScope := models.CheckExecutionChannels(d, "box", []proto.Launcher{
		{Name: "gw-claude", Source: "persona", Agent: "claude"},
	}, i18n.En)
	if chkScope.Status != devicewire.DoctorStatusWarn || len(chkScope.Items) != 1 || !strings.Contains(chkScope.Items[0], "gw-claude") {
		t.Fatalf("out-of-scope managed check = %+v, want warn", chkScope)
	}
}

func TestMachineDoctorChecksStaleSnapshotAndFixRefresh(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	f.sessions["box"] = nil
	// Live launchers.list has a newly added shell alias "fresh-alias", while persisted launchers.zshrc only has "work".
	f.zshrc = map[string][]proto.Launcher{
		"box": {
			{Name: "work", BaseURL: "https://gw.example.com", Source: "zshrc"},
			{Name: "fresh-alias", BaseURL: "https://gw2.example.com", Source: "zshrc"},
		},
	}
	s.models().ModelsConfigState().ZshrcMu.Lock()
	s.models().ModelsConfigState().Zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.models().ModelsConfigState().ZshrcSync = map[string]models.LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.models().ModelsConfigState().ZshrcMu.Unlock()

	// Read-only check catches the stale snapshot gap (fresh-alias is in picker but not yet in execution catalog).
	checks := s.models().MachineDoctorChecks(ctx, "box", i18n.En, false)
	if len(checks) != 1 || checks[0].Name != models.DoctorExecutionChannelsCheck || checks[0].Status != devicewire.DoctorStatusWarn {
		t.Fatalf("read-only doctor checks = %+v, want warn for fresh-alias", checks)
	}
	if !strings.Contains(checks[0].Detail, "fresh-alias") || !strings.Contains(checks[0].Hint, "fresh-alias") {
		t.Fatalf("read-only doctor detail/hint = %+v", checks[0])
	}

	// Fix refreshes the computer's launcher snapshot and clears the stale-snapshot mismatch (plain claude is also ready).
	fixedChecks := s.models().MachineDoctorChecks(ctx, "box", i18n.En, true)
	if len(fixedChecks) != 1 || fixedChecks[0].Name != models.DoctorExecutionChannelsCheck || fixedChecks[0].Status != devicewire.DoctorStatusOK {
		t.Fatalf("post-fix doctor checks = %+v, want ok", fixedChecks)
	}
}
