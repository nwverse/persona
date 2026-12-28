package models

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFinishModelManagedCodexDefaultFallback(t *testing.T) {
	newComponent := func(t *testing.T) *Component {
		t.Helper()
		c, _, _ := modelService(t)
		return c
	}

	t.Run("channel alias omitted model selects first usable chat model", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		if err := c.SaveChannel(ctx, proto.ChannelConfig{
			Name:    "relay-gw",
			BaseURL: "https://relay.example.com/v1",
			APIKey:  "test-key",
			Endpoints: []proto.ChannelEndpoint{
				{Protocol: proto.ProtocolOpenAIResponses},
			},
			ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
			Models: []proto.ChannelModel{
				{Canonical: "vendor/text-embedding-3-large"},
				{Canonical: "vendor/relay-codex-alpha"},
				{Canonical: "vendor/relay-codex-beta"},
			},
		}, nil); err != nil {
			t.Fatalf("SaveChannel: %v", err)
		}

		params := map[string]any{
			"machine_id": "server",
			"exec": proto.ExecTurn{
				Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "relay-gw"},
			},
		}
		if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
			Provider: "launcher.relay-gw-codex",
		}); err != nil {
			t.Fatalf("FinishModel: %v", err)
		}
		if got, _ := params["model"].(string); got != "vendor/relay-codex-alpha" {
			t.Fatalf("params[model] = %q, want %q", got, "vendor/relay-codex-alpha")
		}
		turn, ok := params["exec"].(proto.ExecTurn)
		if !ok || turn.WireModel != "vendor/relay-codex-alpha" || turn.Spec.Model != "vendor/relay-codex-alpha" {
			t.Fatalf("params[exec] = %+v, want WireModel and Spec.Model = vendor/relay-codex-alpha", turn)
		}
	})

	t.Run("standalone managed codex launcher prefers synced gateway listed model", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		putLaunchers(t, c, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "relay-standalone",
				Agent:   "codex",
				BaseURL: "https://relay.example.com/v1",
				Models: []proto.ProviderModel{
					{ID: "vendor/withdrawn-model"},
					{ID: "vendor/listed-chat-model"},
				},
			},
			GatewayCatalog: gatewayCatalogForTest("vendor/text-embedding-3-small", "vendor/listed-chat-model", "vendor/other-chat"),
		})

		params := map[string]any{"machine_id": "server"}
		if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
			Provider: "launcher.relay-standalone",
		}); err != nil {
			t.Fatalf("FinishModel: %v", err)
		}
		if got, _ := params["model"].(string); got != "vendor/listed-chat-model" {
			t.Fatalf("params[model] = %q, want %q", got, "vendor/listed-chat-model")
		}
	})

	t.Run("standalone managed codex launcher falls back to gateway catalog when saved models are empty", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		putLaunchers(t, c, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "relay-synced-only",
				Agent:   "codex",
				BaseURL: "https://relay.example.com/v1",
			},
			GatewayCatalog: gatewayCatalogForTest("whisper-1", "vendor/gateway-first-chat"),
		})

		params := map[string]any{"machine_id": "server"}
		if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
			Provider: "launcher.relay-synced-only",
		}); err != nil {
			t.Fatalf("FinishModel: %v", err)
		}
		if got, _ := params["model"].(string); got != "vendor/gateway-first-chat" {
			t.Fatalf("params[model] = %q, want %q", got, "vendor/gateway-first-chat")
		}
	})

	t.Run("empty or unusable catalog returns actionable error", func(t *testing.T) {
		cases := []struct {
			name     string
			launcher string
			setup    func(t *testing.T, c *Component)
		}{
			{
				name:     "standalone empty catalog",
				launcher: "relay-empty",
				setup: func(t *testing.T, c *Component) {
					putLaunchers(t, c, StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:    "relay-empty",
							Agent:   "codex",
							BaseURL: "https://relay.example.com/v1",
						},
					})
				},
			},
			{
				name:     "standalone non-chat models only",
				launcher: "relay-nonchat",
				setup: func(t *testing.T, c *Component) {
					putLaunchers(t, c, StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:    "relay-nonchat",
							Agent:   "codex",
							BaseURL: "https://relay.example.com/v1",
							Models: []proto.ProviderModel{
								{ID: "text-embedding-3-large"},
								{ID: "whisper-1"},
								{ID: "invalid model with spaces"},
							},
						},
					})
				},
			},
			{
				name:     "fixed channel without codex-compatible models",
				launcher: "fixed-empty-codex",
				setup: func(t *testing.T, c *Component) {
					if err := c.SaveChannel(context.Background(), proto.ChannelConfig{
						Name:    "fixed-empty",
						BaseURL: "https://relay.example.com/v1",
						APIKey:  "test-key",
						Endpoints: []proto.ChannelEndpoint{
							{Protocol: proto.ProtocolAnthropicMessages},
							{Protocol: proto.ProtocolOpenAIResponses},
						},
						ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyFixed},
						Models: []proto.ChannelModel{
							{
								Canonical: "vendor/claude-only",
								Edges:     []proto.ChannelEdge{{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative}},
							},
						},
					}, nil); err != nil {
						t.Fatalf("SaveChannel: %v", err)
					}
				},
			},
			{
				name:     "passthrough channel non-chat models only",
				launcher: "pass-nonchat-codex",
				setup: func(t *testing.T, c *Component) {
					if err := c.SaveChannel(context.Background(), proto.ChannelConfig{
						Name:        "pass-nonchat",
						BaseURL:     "https://relay.example.com/v1",
						APIKey:      "test-key",
						Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
						ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
						Models:      []proto.ChannelModel{{Canonical: "vendor/text-embedding-3-large"}},
					}, nil); err != nil {
						t.Fatalf("SaveChannel: %v", err)
					}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := newComponent(t)
				tc.setup(t, c)
				params := map[string]any{"machine_id": "server"}
				err := c.FinishModel(context.Background(), "assistant", params, assistantwire.ModelBinding{
					Provider: "launcher." + tc.launcher,
				})
				if err == nil {
					t.Fatalf("FinishModel succeeded with params=%v, want error", params)
				}
				want := i18n.T(i18n.En, "assistant-models.err_codex_default_model_unavailable", i18n.Args{"launcher": tc.launcher})
				if !strings.Contains(i18n.Localize(err, i18n.En), want) {
					t.Fatalf("error = %q, want %q", i18n.Localize(err, i18n.En), want)
				}
			})
		}
	})

	t.Run("empty passthrough channel defers to node catalog guard", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		if err := c.SaveChannel(ctx, proto.ChannelConfig{
			Name:        "pass-empty",
			BaseURL:     "https://relay.example.com/v1",
			APIKey:      "test-key",
			Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
			ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		}, nil); err != nil {
			t.Fatalf("SaveChannel: %v", err)
		}
		params := map[string]any{"machine_id": "server"}
		if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
			Provider: "launcher.pass-empty-codex",
		}); err != nil {
			t.Fatalf("FinishModel: %v", err)
		}
		if got, _ := params["model"].(string); got != "" {
			t.Fatalf("params[model] = %q, want empty", got)
		}
	})

	t.Run("explicit model preserves existing behavior", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		putLaunchers(t, c,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-populated",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
					Models:  []proto.ProviderModel{{ID: "vendor/default-one"}, {ID: "vendor/explicit-two"}},
				},
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-empty-explicit",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
				},
			},
		)

		for _, tc := range []struct {
			launcher string
			model    string
		}{
			{"relay-populated", "vendor/explicit-two"},
			{"relay-empty-explicit", "vendor/custom-explicit"},
		} {
			params := map[string]any{"machine_id": "server"}
			if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
				Provider: "launcher." + tc.launcher,
				Model:    tc.model,
			}); err != nil {
				t.Fatalf("FinishModel(%s, %s): %v", tc.launcher, tc.model, err)
			}
			if got, _ := params["model"].(string); got != tc.model {
				t.Fatalf("params[model] = %q, want %q", got, tc.model)
			}
		}
	})

	t.Run("existing conversation follow-up and resume stay isolated from default fallback", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		putLaunchers(t, c,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-existing-populated",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
					Models:  []proto.ProviderModel{{ID: "vendor/relay-codex-alpha"}},
				},
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-existing-empty",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
				},
			},
		)

		for _, tc := range []struct {
			name     string
			launcher string
			params   map[string]any
		}{
			{
				name:     "existing session with populated catalog does not inject model",
				launcher: "relay-existing-populated",
				params: map[string]any{
					"machine_id": "server",
					"session_id": "conv-existing-1",
					"exec":       proto.ExecTurn{Spec: proto.ExecutionSpec{Runtime: "codex"}},
				},
			},
			{
				name:     "existing session with empty catalog does not block follow-up",
				launcher: "relay-existing-empty",
				params: map[string]any{
					"machine_id": "server",
					"session_id": "conv-existing-2",
				},
			},
			{
				name:     "resumed session with empty catalog does not block resume",
				launcher: "relay-existing-empty",
				params: map[string]any{
					"machine_id":        "server",
					"resume_session_id": "conv-resume-1",
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := c.FinishModel(ctx, "assistant", tc.params, assistantwire.ModelBinding{
					Provider: "launcher." + tc.launcher,
				}); err != nil {
					t.Fatalf("FinishModel: %v", err)
				}
				if got, _ := tc.params["model"].(string); got != "" {
					t.Fatalf("params[model] = %q, want empty on existing/resumed session", got)
				}
				if turn, ok := tc.params["exec"].(proto.ExecTurn); ok && (turn.WireModel != "" || turn.Spec.Model != "") {
					t.Fatalf("params[exec] = %+v, want WireModel and Spec.Model untouched", turn)
				}
			})
		}
	})

	t.Run("official openai, configured default, arg overrides, and non-codex launchers stay unchanged", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		putLaunchers(t, c,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "openai-official", Agent: "codex", BaseURL: "https://api.openai.com/v1"}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-pinned", Agent: "codex", BaseURL: "https://relay.example.com/v1", Model: "vendor/pinned"}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-arg-model", Agent: "codex", BaseURL: "https://relay.example.com/v1", Args: []string{"-m", "vendor/arg-model"}}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-arg-c-eq-model", Agent: "codex", BaseURL: "https://relay.example.com/v1", Args: []string{"-c=model=vendor/arg-model"}}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-arg-provider", Agent: "codex", BaseURL: "https://relay.example.com/v1", Args: []string{"-c", "model_provider=mine"}}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-local", Agent: "codex", Local: true, BaseURL: "https://relay.example.com/v1"}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "claude-relay", Agent: "claude", BaseURL: "https://relay.example.com/v1"}},
		)

		for _, name := range []string{"openai-official", "codex-pinned", "codex-arg-model", "codex-arg-c-eq-model", "codex-arg-provider", "codex-local", "claude-relay"} {
			params := map[string]any{"machine_id": "server"}
			if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{
				Provider: "launcher." + name,
			}); err != nil {
				t.Fatalf("FinishModel(%s): %v", name, err)
			}
			if got, _ := params["model"].(string); got != "" {
				t.Fatalf("FinishModel(%s) params[model] = %q, want empty", name, got)
			}
		}
	})

	t.Run("OPENAI_BASE_URL in sealed env matches node parity", func(t *testing.T) {
		c := newComponent(t)
		ctx := context.Background()
		customEnv, err := c.SealKey("OPENAI_BASE_URL=https://relay.example.com/v1")
		if err != nil {
			t.Fatalf("SealKey custom: %v", err)
		}
		officialEnv, err := c.SealKey("OPENAI_BASE_URL=https://api.openai.com/v1")
		if err != nil {
			t.Fatalf("SealKey official: %v", err)
		}
		clearedEnv, err := c.SealKey("OPENAI_BASE_URL=")
		if err != nil {
			t.Fatalf("SealKey cleared: %v", err)
		}
		putLaunchers(t, c,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:   "env-custom-with-models",
					Agent:  "codex",
					Models: []proto.ProviderModel{{ID: "vendor/env-chat-model"}},
				},
				EnvSealed: customEnv,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:  "env-custom-empty",
					Agent: "codex",
				},
				EnvSealed: customEnv,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "env-official-override",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
				},
				EnvSealed: officialEnv,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "env-cleared-override",
					Agent:   "codex",
					BaseURL: "https://relay.example.com/v1",
				},
				EnvSealed: clearedEnv,
			},
		)

		params := map[string]any{"machine_id": "server"}
		if err := c.FinishModel(ctx, "assistant", params, assistantwire.ModelBinding{Provider: "launcher.env-custom-with-models"}); err != nil {
			t.Fatalf("FinishModel(env-custom-with-models): %v", err)
		}
		if got, _ := params["model"].(string); got != "vendor/env-chat-model" {
			t.Fatalf("params[model] = %q, want vendor/env-chat-model", got)
		}

		if err := c.FinishModel(i18n.With(ctx, i18n.En), "assistant", map[string]any{"machine_id": "server"}, assistantwire.ModelBinding{Provider: "launcher.env-custom-empty"}); err == nil {
			t.Fatal("FinishModel(env-custom-empty): expected error, got nil")
		}

		for _, name := range []string{"env-official-override", "env-cleared-override"} {
			p := map[string]any{"machine_id": "server"}
			if err := c.FinishModel(ctx, "assistant", p, assistantwire.ModelBinding{Provider: "launcher." + name}); err != nil {
				t.Fatalf("FinishModel(%s): %v", name, err)
			}
			if got, _ := p["model"].(string); got != "" {
				t.Fatalf("FinishModel(%s) params[model] = %q, want empty", name, got)
			}
		}
	})
}
