package models

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestMergeZshrcAliases(t *testing.T) {
	gw := func(alias string, env map[string]string) ZshrcAlias {
		e := map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com/", "ANTHROPIC_AUTH_TOKEN": "Bearer " + importKeyA}
		for k, v := range env {
			e[k] = v
		}
		return ZshrcAlias{Alias: alias, Env: e, Command: "claude"}
	}
	// own is alias on the gateway as a provider of its own (a variant), with models.
	own := func(alias string, modelList ...proto.ProviderModel) ImportGroup {
		g := ImportGroup{KeySecret: importKeyA, ImportedProvider: ImportedProvider{HasKey: true, Aliases: []string{alias},
			Sources: []ImportSource{{Alias: alias, File: "~/.zshrc"}},
			ManagedLauncher: proto.ManagedLauncher{Name: alias, BaseURL: "https://gw.example.com", Auth: "bearer", Models: modelList,
				Source: "zshrc:" + alias + "@m1", OwnService: proto.OwnServiceUse}}}
		if len(modelList) > 0 {
			g.Model = modelList[0].ID
		}
		return g
	}
	cases := []struct {
		name    string
		aliases []ZshrcAlias
		known   []knownProvider
		want    []ImportGroup
	}{
		{
			name: "one alias with every setting",
			aliases: []ZshrcAlias{{Alias: "gcc", Command: "claude", File: "~/.bashrc", Args: []string{"--dangerously-skip-permissions"}, Env: map[string]string{
				"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": importKeyA, "ANTHROPIC_MODEL": "glm-5[1m]",
				"ANTHROPIC_DEFAULT_OPUS_MODEL": "glm-5[1m]", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "glm-air", "ANTHROPIC_SMALL_FAST_MODEL": "glm-air",
				"CLAUDE_CODE_SUBAGENT_MODEL": "glm-5", "CLAUDE_CODE_SUBAGENT_MODEL_FORCE": "1", "CLAUDE_CODE_EFFORT_LEVEL": "high",
				"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "180000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS": "1000000", "API_TIMEOUT_MS": "600000",
				"ANTHROPIC_CUSTOM_HEADERS": importHeader, "HTTP_PROXY": "http://proxy.example.com:1", "no_proxy": "localhost",
				"ANTHROPIC_CUSTOM_MODEL_OPTION": "glm-x", "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME": "GLM X",
				"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION": "the fast one", "DISABLE_TELEMETRY": "1",
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-test-oauth",
			}}},
			want: []ImportGroup{{KeySecret: importKeyA, HeadersSecret: importHeader, EnvSecret: "DISABLE_TELEMETRY=1", ImportedProvider: ImportedProvider{
				HasKey: true, HasEnv: true, EnvNames: []string{"DISABLE_TELEMETRY"},
				SkippedEnv: []SkippedEnv{{Name: "CLAUDE_CODE_OAUTH_TOKEN", Reason: "credential"}},
				Aliases:    []string{"gcc"}, Sources: []ImportSource{{Alias: "gcc", File: "~/.bashrc"}},
				ManagedLauncher: proto.ManagedLauncher{Name: "gcc", BaseURL: "https://gw.example.com", Auth: "api_key", Model: "glm-5",
					Args: []string{"--dangerously-skip-permissions"}, Models: []proto.ProviderModel{{ID: "glm-5", ContextWindow: 1000000}},
					OpusModel: "glm-5", HaikuModel: "glm-air", SmallModel: "glm-air", SubagentModel: "glm-5", SubagentForce: true,
					CustomModel: "glm-x", CustomModelName: "GLM X", CustomModelDescription: "the fast one",
					Effort: "high", CompactWindow: 180000, MaxContext: 1000000, TimeoutMS: 600000, HasHeaders: true,
					Proxy: "http://proxy.example.com:1", NoProxy: "localhost", Source: "zshrc:gcc@m1", OwnService: proto.OwnServiceUse},
			}}},
		},
		{
			name: "same gateway and key merge their models; the first alias names it",
			aliases: []ZshrcAlias{
				gw("kimi", map[string]string{"ANTHROPIC_MODEL": "kimi-k3"}),
				gw("kimi2", map[string]string{"ANTHROPIC_MODEL": "kimi-k3[1m]"}),
				gw("kimi3", map[string]string{"ANTHROPIC_MODEL": "kimi-flash"}),
			},
			known: []knownProvider{{Name: "stored", BaseURL: "https://gw.example.com", Key: importKeyA}},
			want: []ImportGroup{{KeySecret: importKeyA, ImportedProvider: ImportedProvider{
				HasKey: true, Aliases: []string{"kimi", "kimi2", "kimi3"}, Existing: "stored",
				Sources: []ImportSource{{Alias: "kimi", File: "~/.zshrc"}, {Alias: "kimi2", File: "~/.zshrc"}, {Alias: "kimi3", File: "~/.zshrc"}},
				ManagedLauncher: proto.ManagedLauncher{Name: "kimi", BaseURL: "https://gw.example.com", Auth: "bearer", Model: "kimi-k3",
					Models: []proto.ProviderModel{{ID: "kimi-k3", ContextWindow: 1000000}, {ID: "kimi-flash"}}, Source: "zshrc:kimi@m1",
					OwnService: proto.OwnServiceUse},
			}, VariantGroups: []ImportGroup{ // the stored one was not made from any of them: each variant would be new
				own("kimi", proto.ProviderModel{ID: "kimi-k3"}), own("kimi2", proto.ProviderModel{ID: "kimi-k3", ContextWindow: 1000000}),
				own("kimi3", proto.ProviderModel{ID: "kimi-flash"}),
			}}},
		},
		{
			name: "another key is another provider; plain claude, codex and bad names",
			aliases: []ZshrcAlias{
				gw("a.cc", map[string]string{"ANTHROPIC_MODEL": "m"}),
				gw("1cc", map[string]string{"ANTHROPIC_AUTH_TOKEN": importKeyB}),
				{Alias: "plain", Command: "claude", Env: map[string]string{"ANTHROPIC_MODEL": "opus"}},
				{Alias: "cx", Command: "codex", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://x.example.com"}},
			},
			known: []knownProvider{{Name: "other-key", BaseURL: "https://gw.example.com", Key: importKeyB + "-no"}},
			want: []ImportGroup{
				{KeySecret: importKeyA, ImportedProvider: ImportedProvider{HasKey: true, Aliases: []string{"a.cc"},
					Sources: []ImportSource{{Alias: "a.cc", File: "~/.zshrc"}}, ManagedLauncher: proto.ManagedLauncher{
						Name: "a-cc", BaseURL: "https://gw.example.com", Auth: "bearer", Model: "m", Models: []proto.ProviderModel{{ID: "m"}},
						Source: "zshrc:a.cc@m1", OwnService: proto.OwnServiceUse}}},
				{KeySecret: importKeyB, ImportedProvider: ImportedProvider{HasKey: true, Aliases: []string{"1cc"},
					Sources: []ImportSource{{Alias: "1cc", File: "~/.zshrc"}}, ManagedLauncher: proto.ManagedLauncher{
						Name: "zshrc_1cc", BaseURL: "https://gw.example.com", Auth: "bearer", Source: "zshrc:1cc@m1", OwnService: proto.OwnServiceUse}}},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := MergeZshrcAliases("m1", c.aliases, c.known)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}
