package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func TestGatewayCatalogWindowSuffixMatching(t *testing.T) {
	messagesLauncher := func(catalog ...string) StoredLauncher {
		return StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:      "example-gateway",
				Kind:      "launcher",
				API:       "messages",
				Auth:      "bearer",
				BaseURL:   "https://gateway.example.com",
				Model:     "org/claude-opus-4-6",
				OpusModel: "org/claude-opus-4-6",
			},
			GatewayCatalog: gatewayCatalogForTest(catalog...),
		}
	}

	t.Run("messages catalog with 1m suffix admits bare and mixed-case configured models", func(t *testing.T) {
		l := messagesLauncher("org/claude-opus-4-6[1m]")
		for _, id := range []string{"org/claude-opus-4-6", "Org/Claude-Opus-4-6", " org/claude-opus-4-6 ", "org/claude-opus-4-6[1M]", "opus", "opus[1m]"} {
			if checked, unlisted := UnlistedGatewayModel(l, id); unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = (%q, true), want listed", id, checked)
			}
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "org/claude-opus-4-6"); !ok || matched != "org/claude-opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(bare vs [1m] catalog) = (%q, %v), want (%q, true)", matched, ok, "org/claude-opus-4-6[1m]")
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "Org/Claude-Opus-4-6[1M]"); !ok || matched != "org/claude-opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(mixed-case [1M] vs [1m] catalog) = (%q, %v), want (%q, true)", matched, ok, "org/claude-opus-4-6[1m]")
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"org/claude-opus-4-6", "Org/Claude-Opus-4-6", "opus", "opus[1m]"})
		if len(unlisted) != 0 {
			t.Errorf("reconcileGatewayCatalog unlisted = %v, want empty", unlisted)
		}

		// Node rows using the bare ID survive when the reconciled catalog carries the [1m] ID.
		withCatalog := l
		withCatalog.Models = []proto.ProviderModel{{ID: "org/claude-opus-4-6[1m]"}}
		kept := gatewayLauncherModelRows(proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "org/claude-opus-4-6"},
				{ID: "opus", Resolved: "org/claude-opus-4-6"},
				{ID: "org/retired-model"},
			},
		}, withCatalog)
		var keptIDs []string
		for _, m := range kept.Models {
			keptIDs = append(keptIDs, m.ID)
		}
		if !slices.Equal(keptIDs, []string{"org/claude-opus-4-6", "opus"}) {
			t.Errorf("gatewayLauncherModelRows kept = %v, want [org/claude-opus-4-6 opus]", keptIDs)
		}
	})

	t.Run("messages bare catalog admits mixed-case 1m configured models", func(t *testing.T) {
		l := messagesLauncher("Org/Claude-Opus-4-6")
		l.Model = "org/claude-opus-4-6[1m]"
		l.OpusModel = "org/claude-opus-4-6[1M]"
		for _, id := range []string{"", "org/claude-opus-4-6[1m]", "org/claude-opus-4-6[1M]", "ORG/CLAUDE-OPUS-4-6", "opus"} {
			if checked, unlisted := UnlistedGatewayModel(l, id); unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = (%q, true), want listed", id, checked)
			}
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "org/claude-opus-4-6[1M]"); !ok || matched != "Org/Claude-Opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(mixed-case [1M] vs bare catalog) = (%q, %v), want (%q, true)", matched, ok, "Org/Claude-Opus-4-6[1m]")
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"org/claude-opus-4-6[1m]", "org/claude-opus-4-6[1M]", "opus"})
		if len(unlisted) != 0 {
			t.Errorf("reconcileGatewayCatalog unlisted = %v, want empty", unlisted)
		}
	})

	t.Run("negative controls keep absent, cross-route, disabled-1m, non-messages, and non-chat models unlisted", func(t *testing.T) {
		l := messagesLauncher("vendor-a/claude-opus-4-6", "vendor-a/claude-sonnet-4-6[1m]", "whisper-1", "text-embedding-3-large")
		for _, absent := range []string{
			"vendor-a/retired-model",
			"vendor-a/retired-model[1m]",
			"vendor-b/claude-opus-4-6",
			"vendor-b/claude-sonnet-4-6",
			"claude-opus-4-6",
			"claude-sonnet-4-6",
			"[1m]",
			"whisper-1",
			"whisper-1[1m]",
			"text-embedding-3-large",
		} {
			if _, unlisted := UnlistedGatewayModel(l, absent); !unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = listed, want unlisted", absent)
			}
			if _, ok := gatewayCatalogMatchedModel(l, absent); ok {
				t.Errorf("gatewayCatalogMatchedModel(%q) matched, want false", absent)
			}
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"vendor-a/retired-model", "vendor-b/claude-opus-4-6", "claude-sonnet-4-6"})
		for _, want := range []string{"vendor-a/retired-model", "vendor-b/claude-opus-4-6", "claude-sonnet-4-6"} {
			if !slices.Contains(unlisted, want) {
				t.Errorf("reconcileGatewayCatalog unlisted = %v, missing %q", unlisted, want)
			}
		}

		// Opting out of [1m] blocks suffix equivalence in both directions.
		no1M := messagesLauncher("org/claude-opus-4-6", "org/claude-sonnet-4-6[1m]")
		no1M.DisableOneMillionSuffix = true
		if _, unlisted := UnlistedGatewayModel(no1M, "org/claude-opus-4-6[1m]"); !unlisted {
			t.Error("DisableOneMillionSuffix allowed [1m] against bare catalog entry")
		}
		if _, unlisted := UnlistedGatewayModel(no1M, "org/claude-sonnet-4-6"); !unlisted {
			t.Error("DisableOneMillionSuffix allowed bare ID against [1m] catalog entry")
		}
		if _, ok := gatewayCatalogMatchedModel(no1M, "org/claude-sonnet-4-6"); ok {
			t.Error("gatewayCatalogMatchedModel matched bare ID against [1m] when DisableOneMillionSuffix is true")
		}

		// Non-Messages launchers never equate bare and [1m] IDs in either direction.
		for _, nonMessages := range []StoredLauncher{
			{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", API: "responses"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
			{ManagedLauncher: proto.ManagedLauncher{Name: "chat-api", Kind: "api", API: "chat"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
			{ManagedLauncher: proto.ManagedLauncher{Name: "resp-api", Kind: "api", API: "responses"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
		} {
			if _, unlisted := UnlistedGatewayModel(nonMessages, "gpt-5[1m]"); !unlisted {
				t.Errorf("%s allowed [1m] against bare catalog entry", nonMessages.Name)
			}
			if _, unlisted := UnlistedGatewayModel(nonMessages, "gpt-5-pro"); !unlisted {
				t.Errorf("%s allowed bare ID against [1m] catalog entry", nonMessages.Name)
			}
		}
	})
}

func TestUnlistedGatewayCandidatePreservesDirectlyListedModel(t *testing.T) {
	t.Run("stale node 1m row does not mark bare listed candidate unlisted when 1m suffix is disabled", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "bare-gw", Agent: "claude", Model: "org/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "org/chat-model[1m]", Default: true}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "bare-gw",
				Kind:                    "launcher",
				API:                     "messages",
				BaseURL:                 "https://gateway.example.com",
				Model:                   "org/other-default",
				Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
				DisableOneMillionSuffix: true,
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: "org/chat-model"},
				},
			},
		})
		if checked, unlisted := s.UnlistedGatewayCandidate(context.Background(), "server", "bare-gw", "org/chat-model"); unlisted {
			t.Fatalf("UnlistedGatewayCandidate(bare listed model with stale [1m] node row) = (%q, true), want listed", checked)
		}
		profile := &ModelProfile{ID: "bare", Tiers: map[string]ModelTier{
			"core": {Launcher: "bare-gw", Model: "org/chat-model"},
		}}
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
		if err != nil {
			t.Fatalf("PickTierCandidate refused directly listed bare model: %v", err)
		}
		if got := pick.Tier.First(); got.Launcher != "bare-gw" || got.Model != "org/chat-model" {
			t.Fatalf("selected candidate = %+v, want bare-gw / org/chat-model", got)
		}
	})

	t.Run("stale node bare echo does not mark prefixed listed candidate unlisted", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "prefixed-gw", Agent: "claude", Model: "vendor/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "chat-model", Default: true}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "prefixed-gw",
				Kind:    "launcher",
				API:     "messages",
				BaseURL: "https://gateway.example.com",
				Model:   "vendor/other-default",
				Models:  []proto.ProviderModel{{ID: "vendor/other-default"}},
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "vendor/other-default"},
					{ID: "vendor/chat-model"},
				},
			},
		})
		if checked, unlisted := s.UnlistedGatewayCandidate(context.Background(), "server", "prefixed-gw", "vendor/chat-model"); unlisted {
			t.Fatalf("UnlistedGatewayCandidate(prefixed listed model with bare node echo) = (%q, true), want listed", checked)
		}
	})

	t.Run("tier picker selects bare candidate when messages gateway catalog lists 1m variant", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "gw-1m", Agent: "claude", Model: "org/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "org/other-default"}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "gw-1m",
				Kind:    "launcher",
				API:     "messages",
				BaseURL: "https://gateway.example.com",
				Model:   "org/other-default",
				Models:  []proto.ProviderModel{{ID: "org/other-default"}},
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: "org/claude-opus-4-6[1m]"},
				},
			},
		})
		profile := &ModelProfile{ID: "window-match", Tiers: map[string]ModelTier{
			"core": {Candidates: []TierCandidate{
				{Launcher: "gw-1m", Model: "org/retired-model"},
				{Launcher: "gw-1m", Model: "org/claude-opus-4-6"},
			}},
		}}
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
		if err != nil {
			t.Fatalf("PickTierCandidate failed on bare candidate matching [1m] catalog entry: %v", err)
		}
		if got := pick.Tier.First(); got.Launcher != "gw-1m" || got.Model != "org/claude-opus-4-6[1m]" {
			t.Fatalf("selected candidate = %+v, want gw-1m / org/claude-opus-4-6[1m]", got)
		}
	})
}

func TestTierSelectionPreservesCatalogValidatedSpelling(t *testing.T) {
	t.Run("choose and keep preserve bare catalog model over stale 1m node row when 1m is disabled", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			candidate string
			wantModel string
			keep      bool
		}{
			{name: "choose exact bare", candidate: "org/chat-model", wantModel: "org/chat-model"},
			{name: "keep exact bare", candidate: "org/chat-model", wantModel: "org/chat-model", keep: true},
			{name: "choose mixed-case bare", candidate: "ORG/CHAT-MODEL", wantModel: "org/chat-model"},
			{name: "keep mixed-case bare", candidate: "ORG/CHAT-MODEL", wantModel: "org/chat-model", keep: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, _ := modelService(t)
				f.launcherList = []proto.Launcher{
					{Name: "bare-gw", Agent: "claude", Model: "org/other-default"},
					{Name: "backup-gw", Agent: "claude", Model: "org/backup-model"},
				}
				f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
					var req struct {
						Launcher string `json:"launcher"`
					}
					_ = json.Unmarshal(raw, &req)
					if req.Launcher == "backup-gw" {
						return proto.LauncherModels{
							Agent:  "claude",
							Models: []proto.AgentModel{{ID: "org/backup-model", Default: true}},
						}, nil
					}
					return proto.LauncherModels{
						Agent:  "claude",
						Models: []proto.AgentModel{{ID: "org/chat-model[1m]", Default: true}},
					}, nil
				})
				putLaunchers(t, s,
					StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:                    "bare-gw",
							Kind:                    "launcher",
							API:                     "messages",
							BaseURL:                 "https://gateway.example.com",
							Model:                   "org/other-default",
							Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
							DisableOneMillionSuffix: true,
						},
						GatewayCatalog: &gatewayModelCatalog{
							SyncedAt: time.Now().UTC(),
							Models: []proto.ProviderModel{
								{ID: "org/other-default"},
								{ID: "org/chat-model"},
							},
						},
					},
					StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:    "backup-gw",
							Kind:    "launcher",
							API:     "messages",
							BaseURL: "https://backup.example.com",
							Model:   "org/backup-model",
							Models:  []proto.ProviderModel{{ID: "org/backup-model"}},
						},
						GatewayCatalog: &gatewayModelCatalog{
							SyncedAt: time.Now().UTC(),
							Models:   []proto.ProviderModel{{ID: "org/backup-model"}},
						},
					},
				)
				profile := &ModelProfile{ID: "trial", Tiers: map[string]ModelTier{
					"core": {
						CandidatePolicy: CandidatePolicyOrdered,
						Candidates: []TierCandidate{
							{Launcher: "bare-gw", Model: tc.candidate},
							{Launcher: "backup-gw", Model: "org/backup-model"},
						},
					},
				}}
				facts := TierFacts{Machine: "server", Profile: profile}
				if tc.keep {
					facts.Keep = &TierKeep{Prev: TaskDispatch{
						Tier: "core", Candidate: 0, Launcher: "bare-gw", Model: tc.candidate,
					}}
				}
				pick, err := s.PickTierCandidate(context.Background(), "core", facts)
				if err != nil {
					t.Fatalf("PickTierCandidate failed: %v", err)
				}
				if got := pick.Tier.First(); got.Launcher != "bare-gw" || got.Model != tc.wantModel {
					t.Fatalf("selected candidate = %+v, want bare-gw / %s", got, tc.wantModel)
				}
				if tc.keep && pick.Reason != DispatchKept {
					t.Fatalf("keep pick reason = %q, want %q", pick.Reason, DispatchKept)
				}
			})
		}
	})

	t.Run("choose and keep preserve prefixed catalog model over stale bare node echo", func(t *testing.T) {
		for _, keep := range []bool{false, true} {
			name := "choose"
			if keep {
				name = "keep"
			}
			t.Run(name, func(t *testing.T) {
				s, f, _ := modelService(t)
				f.launcherList = []proto.Launcher{
					{Name: "prefixed-gw", Agent: "claude", Model: "vendor/other-default"},
					{Name: "backup-gw", Agent: "claude", Model: "vendor/backup-model"},
				}
				f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
					var req struct {
						Launcher string `json:"launcher"`
					}
					_ = json.Unmarshal(raw, &req)
					if req.Launcher == "backup-gw" {
						return proto.LauncherModels{
							Agent:  "claude",
							Models: []proto.AgentModel{{ID: "vendor/backup-model", Default: true}},
						}, nil
					}
					return proto.LauncherModels{
						Agent:  "claude",
						Models: []proto.AgentModel{{ID: "chat-model", Default: true}},
					}, nil
				})
				putLaunchers(t, s,
					StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:    "prefixed-gw",
							Kind:    "launcher",
							API:     "messages",
							BaseURL: "https://gateway.example.com",
							Model:   "vendor/other-default",
							Models:  []proto.ProviderModel{{ID: "vendor/other-default"}},
						},
						GatewayCatalog: &gatewayModelCatalog{
							SyncedAt: time.Now().UTC(),
							Models: []proto.ProviderModel{
								{ID: "vendor/other-default"},
								{ID: "vendor/chat-model"},
							},
						},
					},
					StoredLauncher{
						ManagedLauncher: proto.ManagedLauncher{
							Name:    "backup-gw",
							Kind:    "launcher",
							API:     "messages",
							BaseURL: "https://backup.example.com",
							Model:   "vendor/backup-model",
							Models:  []proto.ProviderModel{{ID: "vendor/backup-model"}},
						},
						GatewayCatalog: &gatewayModelCatalog{
							SyncedAt: time.Now().UTC(),
							Models:   []proto.ProviderModel{{ID: "vendor/backup-model"}},
						},
					},
				)
				profile := &ModelProfile{ID: "trial", Tiers: map[string]ModelTier{
					"core": {
						CandidatePolicy: CandidatePolicyOrdered,
						Candidates: []TierCandidate{
							{Launcher: "prefixed-gw", Model: "vendor/chat-model"},
							{Launcher: "backup-gw", Model: "vendor/backup-model"},
						},
					},
				}}
				facts := TierFacts{Machine: "server", Profile: profile}
				if keep {
					facts.Keep = &TierKeep{Prev: TaskDispatch{
						Tier: "core", Candidate: 0, Launcher: "prefixed-gw", Model: "vendor/chat-model",
					}}
				}
				pick, err := s.PickTierCandidate(context.Background(), "core", facts)
				if err != nil {
					t.Fatalf("PickTierCandidate failed: %v", err)
				}
				if got := pick.Tier.First(); got.Launcher != "prefixed-gw" || got.Model != "vendor/chat-model" {
					t.Fatalf("selected candidate = %+v, want prefixed-gw / vendor/chat-model", got)
				}
			})
		}
	})

	t.Run("disallowed 1m and retired candidates remain rejected while valid aliases resolve", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{
			{Name: "bare-gw", Agent: "claude", Model: "org/claude-opus-4-6"},
			{Name: "backup-gw", Agent: "claude", Model: "org/backup-model"},
		}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
			var req struct {
				Launcher string `json:"launcher"`
			}
			_ = json.Unmarshal(raw, &req)
			if req.Launcher == "backup-gw" {
				return proto.LauncherModels{
					Agent:  "claude",
					Models: []proto.AgentModel{{ID: "org/backup-model", Default: true}},
				}, nil
			}
			return proto.LauncherModels{
				Agent: "claude",
				Models: []proto.AgentModel{
					{ID: "org/claude-opus-4-6[1m]", Default: true},
					{ID: "org/claude-opus-4-6"},
					{ID: "opus", Resolved: "org/claude-opus-4-6"},
				},
			}, nil
		})
		putLaunchers(t, s,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:                    "bare-gw",
					Kind:                    "launcher",
					API:                     "messages",
					BaseURL:                 "https://gateway.example.com",
					Model:                   "org/claude-opus-4-6",
					OpusModel:               "org/claude-opus-4-6",
					Models:                  []proto.ProviderModel{{ID: "org/claude-opus-4-6"}},
					DisableOneMillionSuffix: true,
				},
				GatewayCatalog: &gatewayModelCatalog{
					SyncedAt: time.Now().UTC(),
					Models:   []proto.ProviderModel{{ID: "org/claude-opus-4-6"}},
				},
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "backup-gw",
					Kind:    "launcher",
					API:     "messages",
					BaseURL: "https://backup.example.com",
					Model:   "org/backup-model",
					Models:  []proto.ProviderModel{{ID: "org/backup-model"}},
				},
				GatewayCatalog: &gatewayModelCatalog{
					SyncedAt: time.Now().UTC(),
					Models:   []proto.ProviderModel{{ID: "org/backup-model"}},
				},
			},
		)

		// Explicitly requesting the disallowed [1m] spelling when DisableOneMillionSuffix is true
		// must fail over to backup-gw even though the node cache still holds the stale [1m] row.
		profileDisallowed := &ModelProfile{ID: "disallowed-1m", Tiers: map[string]ModelTier{
			"core": {
				CandidatePolicy: CandidatePolicyOrdered,
				Candidates: []TierCandidate{
					{Launcher: "bare-gw", Model: "org/claude-opus-4-6[1m]"},
					{Launcher: "backup-gw", Model: "org/backup-model"},
				},
			},
		}}
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profileDisallowed})
		if err != nil {
			t.Fatalf("PickTierCandidate(disallowed 1m failover) failed: %v", err)
		}
		if got := pick.Tier.First(); got.Launcher != "backup-gw" || got.Model != "org/backup-model" {
			t.Fatalf("disallowed [1m] selected = %+v, want failover to backup-gw / org/backup-model", got)
		}

		// A genuinely retired model must still be rejected and fail over to backup-gw.
		profileRetired := &ModelProfile{ID: "retired-model", Tiers: map[string]ModelTier{
			"core": {
				CandidatePolicy: CandidatePolicyOrdered,
				Candidates: []TierCandidate{
					{Launcher: "bare-gw", Model: "org/retired-model"},
					{Launcher: "backup-gw", Model: "org/backup-model"},
				},
			},
		}}
		pickRetired, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profileRetired})
		if err != nil {
			t.Fatalf("PickTierCandidate(retired failover) failed: %v", err)
		}
		if got := pickRetired.Tier.First(); got.Launcher != "backup-gw" || got.Model != "org/backup-model" {
			t.Fatalf("retired model selected = %+v, want failover to backup-gw / org/backup-model", got)
		}

		// Valid tier alias "opus" still resolves cleanly when its target is listed in the catalog.
		profileAlias := &ModelProfile{ID: "valid-alias", Tiers: map[string]ModelTier{
			"core": {
				CandidatePolicy: CandidatePolicyOrdered,
				Candidates: []TierCandidate{
					{Launcher: "bare-gw", Model: "opus"},
					{Launcher: "backup-gw", Model: "org/backup-model"},
				},
			},
		}}
		pickAlias, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profileAlias})
		if err != nil {
			t.Fatalf("PickTierCandidate(valid alias) failed: %v", err)
		}
		if got := pickAlias.Tier.First(); got.Launcher != "bare-gw" || got.Model == "" {
			t.Fatalf("valid alias selected = %+v, want bare-gw", got)
		}
	})
}

func TestTierSelectionCatalogPreservationProperties(outerT *testing.T) {
	baseGen := rapid.Custom(func(t *rapid.T) string {
		prefix := rapid.SampledFrom([]string{"", "org/", "vendor/"}).Draw(t, "prefix")
		family := rapid.SampledFrom([]string{"claude-opus-4-6", "claude-sonnet-4-6", "gpt-5"}).Draw(t, "family")
		return prefix + family
	})
	varyCase := func(t *rapid.T, s, label string) string {
		switch rapid.IntRange(0, 2).Draw(t, label) {
		case 1:
			return strings.ToUpper(s)
		case 2:
			return strings.ToLower(s)
		default:
			return s
		}
	}

	s, f, _ := modelService(outerT)
	var curAgent, curStaleNodeID string
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct {
			Launcher string `json:"launcher"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.Launcher == "backup-gw" {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "org/backup-model", Default: true}},
			}, nil
		}
		return proto.LauncherModels{
			Agent:  curAgent,
			Models: []proto.AgentModel{{ID: curStaleNodeID, Default: true}},
		}, nil
	})
	backup := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "backup-gw",
			Kind:    "launcher",
			Agent:   "claude",
			API:     "messages",
			BaseURL: "https://backup.example.com",
			Model:   "org/backup-model",
			Models:  []proto.ProviderModel{{ID: "org/backup-model"}},
		},
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models:   []proto.ProviderModel{{ID: "org/backup-model"}},
		},
	}

	rapid.Check(outerT, func(t *rapid.T) {
		catBase := baseGen.Draw(t, "catBase")
		catSuffix := rapid.SampledFrom([]string{"", "[1m]"}).Draw(t, "catSuffix")
		catID := catBase + catSuffix

		disable1M := rapid.Bool().Draw(t, "disable1M")
		api := rapid.SampledFrom([]string{"messages", "responses"}).Draw(t, "api")
		agent := "claude"
		if api == "responses" {
			agent = "codex"
		}

		staleMode := rapid.SampledFrom([]string{"1m", "bare", "leaf"}).Draw(t, "staleMode")
		var staleNodeID string
		switch staleMode {
		case "1m":
			staleNodeID = catBase + "[1m]"
		case "bare":
			staleNodeID = catBase
		default:
			if idx := strings.LastIndexByte(catBase, '/'); idx >= 0 {
				staleNodeID = catBase[idx+1:]
			} else {
				staleNodeID = catBase + "[1m]"
			}
		}

		sameBase := rapid.Bool().Draw(t, "sameBase")
		queryBase := catBase
		if !sameBase {
			queryBase = "retired/other-model"
		}
		querySuffix := rapid.SampledFrom([]string{"", "[1m]"}).Draw(t, "querySuffix")
		queryID := varyCase(t, queryBase, "queryCase") + querySuffix
		useKeep := rapid.Bool().Draw(t, "useKeep")

		primary := StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "primary-gw",
				Kind:                    "launcher",
				Agent:                   agent,
				API:                     api,
				BaseURL:                 "https://gateway.example.com",
				Model:                   "org/other-default",
				Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
				DisableOneMillionSuffix: disable1M,
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: catID},
				},
			},
		}

		curAgent, curStaleNodeID = agent, staleNodeID
		f.launcherList = []proto.Launcher{
			{Name: "primary-gw", Agent: agent, Model: "org/other-default"},
			{Name: "backup-gw", Agent: "claude", Model: "org/backup-model"},
		}
		putLaunchers(outerT, s, primary, backup)
		s.invalidateGatewayModelRows("primary-gw")

		profile := &ModelProfile{ID: "prop", Tiers: map[string]ModelTier{
			"core": {
				CandidatePolicy: CandidatePolicyOrdered,
				Candidates: []TierCandidate{
					{Launcher: "primary-gw", Model: queryID},
					{Launcher: "backup-gw", Model: "org/backup-model"},
				},
			},
		}}
		facts := TierFacts{Machine: "server", Profile: profile}
		if useKeep {
			facts.Keep = &TierKeep{Prev: TaskDispatch{
				Tier: "core", Candidate: 0, Launcher: "primary-gw", Model: queryID,
			}}
		}
		pick, err := s.PickTierCandidate(context.Background(), "core", facts)
		if err != nil {
			t.Fatalf("PickTierCandidate failed: %v", err)
		}
		got := pick.Tier.First()
		_, queryUnlisted := UnlistedGatewayModel(primary, queryID)
		if !queryUnlisted {
			if got.Launcher != "primary-gw" {
				t.Fatalf("listed candidate cat=%q query=%q stale=%q api=%s disable1M=%v keep=%v fell over to %+v",
					catID, queryID, staleNodeID, api, disable1M, useKeep, got)
			}
			if _, dispatchedUnlisted := UnlistedGatewayModel(primary, got.Model); dispatchedUnlisted {
				t.Fatalf("dispatched model %q is unlisted by catalog %q (query=%q stale=%q api=%s disable1M=%v keep=%v)",
					got.Model, catID, queryID, staleNodeID, api, disable1M, useKeep)
			}
		} else if got.Launcher == "primary-gw" {
			if _, dispatchedUnlisted := UnlistedGatewayModel(primary, got.Model); dispatchedUnlisted {
				t.Fatalf("unlisted query=%q dispatched catalog-disallowed model %q (cat=%q stale=%q api=%s disable1M=%v keep=%v)",
					queryID, got.Model, catID, staleNodeID, api, disable1M, useKeep)
			}
		}
	})
}

func TestGatewayCatalogWindowMatchingProperties(t *testing.T) {
	chatIDGen := rapid.Custom(func(t *rapid.T) string {
		prefix := rapid.SampledFrom([]string{"", "org/", "vendor/", "acme/team/"}).Draw(t, "prefix")
		family := rapid.SampledFrom([]string{"claude-opus", "claude-sonnet", "claude-haiku", "gemini-pro", "gpt-5", "kimi-k2"}).Draw(t, "family")
		ver := rapid.SampledFrom([]string{"-4-6", "-5-2", "-20260501", ""}).Draw(t, "ver")
		return prefix + family + ver
	})
	varyCase := func(t *rapid.T, s, label string) string {
		mode := rapid.IntRange(0, 2).Draw(t, label)
		switch mode {
		case 1:
			return strings.ToUpper(s)
		case 2:
			return strings.ToLower(s)
		default:
			return s
		}
	}
	suffixGen := func(t *rapid.T, label string) string {
		return rapid.SampledFrom([]string{"", "[1m]", "[1M]"}).Draw(t, label)
	}

	rapid.Check(t, func(t *rapid.T) {
		catBase := chatIDGen.Draw(t, "catBase")
		catSuffix := suffixGen(t, "catSuffix")
		catID := varyCase(t, catBase, "catCase") + catSuffix

		sameBase := rapid.Bool().Draw(t, "sameBase")
		queryBase := catBase
		if !sameBase {
			queryBase = chatIDGen.Draw(t, "otherBase")
		}
		querySuffix := suffixGen(t, "querySuffix")
		queryID := varyCase(t, queryBase, "queryCase") + querySuffix

		agent := rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, "agent")
		api := rapid.SampledFrom([]string{"messages", "chat", "responses"}).Draw(t, "api")
		disable1M := rapid.Bool().Draw(t, "disable1M")

		l := StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "prop-gw",
				Kind:                    "launcher",
				Agent:                   agent,
				API:                     api,
				BaseURL:                 "https://gateway.example.com",
				DisableOneMillionSuffix: disable1M,
			},
			GatewayCatalog: gatewayCatalogForTest(catID),
		}

		_, unlisted := UnlistedGatewayModel(l, queryID)
		_, matched := gatewayCatalogMatchedModel(l, queryID)
		_, reconciledUnlisted := reconcileGatewayCatalog(l, []string{queryID})
		inReconciledUnlisted := slices.Contains(reconciledUnlisted, queryID)

		if unlisted == matched {
			t.Fatalf("UnlistedGatewayModel=%v disagrees with gatewayCatalogMatchedModel=%v for cat=%q query=%q (messages=%v disable1M=%v)",
				unlisted, matched, catID, queryID, l.MessagesBase(), disable1M)
		}
		if unlisted != inReconciledUnlisted {
			t.Fatalf("UnlistedGatewayModel=%v disagrees with reconcileGatewayCatalog unlisted=%v for cat=%q query=%q",
				unlisted, reconciledUnlisted, catID, queryID)
		}

		baseEqual := strings.EqualFold(catBase, queryBase)
		exactFold := strings.EqualFold(catID, queryID)
		wantListed := exactFold || (baseEqual && l.MessagesBase() && !disable1M)
		if unlisted == wantListed {
			t.Fatalf("cat=%q query=%q messages=%v disable1M=%v: unlisted=%v, want unlisted=%v",
				catID, queryID, l.MessagesBase(), disable1M, unlisted, !wantListed)
		}
	})
}

func TestTierSelectionWithSettingsMemoUsesRefreshedCatalog(t *testing.T) {
	for _, tc := range []struct {
		name           string
		candidate      string
		disable1M      bool
		staleNodeModel string
		keep           bool
		wantLauncher   string
		wantModel      string
	}{
		{
			name:           "choose accepts newly published model on first dispatch under settings memo",
			candidate:      "org/new-published-model",
			staleNodeModel: "org/other-default",
			wantLauncher:   "sync-gw",
			wantModel:      "org/new-published-model",
		},
		{
			name:           "keep accepts newly published model under settings memo",
			candidate:      "org/new-published-model",
			staleNodeModel: "org/other-default",
			keep:           true,
			wantLauncher:   "sync-gw",
			wantModel:      "org/new-published-model",
		},
		{
			name:           "choose under settings memo preserves bare published model over stale 1m node row when 1m disabled",
			candidate:      "org/new-published-model",
			disable1M:      true,
			staleNodeModel: "org/new-published-model[1m]",
			wantLauncher:   "sync-gw",
			wantModel:      "org/new-published-model",
		},
		{
			name:           "still absent model after refresh fails over to backup",
			candidate:      "org/still-absent-model",
			staleNodeModel: "org/other-default",
			wantLauncher:   "backup-gw",
			wantModel:      "org/backup-model",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"data":[{"id":"org/other-default"},{"id":"org/new-published-model"}]}`)
			}))
			defer gw.Close()

			s, f, _ := modelService(t)
			s.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "key")))
			key, err := s.SealKey("example-key")
			if err != nil {
				t.Fatal(err)
			}

			f.launcherList = []proto.Launcher{
				{Name: "sync-gw", Agent: "claude", Model: "org/other-default"},
				{Name: "backup-gw", Agent: "claude", Model: "org/backup-model"},
			}
			f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
				var req struct {
					Launcher string `json:"launcher"`
				}
				_ = json.Unmarshal(raw, &req)
				if req.Launcher == "backup-gw" {
					return proto.LauncherModels{
						Agent:  "claude",
						Models: []proto.AgentModel{{ID: "org/backup-model", Default: true}},
					}, nil
				}
				return proto.LauncherModels{
					Agent:  "claude",
					Models: []proto.AgentModel{{ID: tc.staleNodeModel, Default: true}},
				}, nil
			})

			expired := time.Now().UTC().Add(-10 * time.Minute)
			putLaunchers(t, s,
				StoredLauncher{
					ManagedLauncher: proto.ManagedLauncher{
						Name:                    "sync-gw",
						Kind:                    "launcher",
						API:                     "messages",
						Auth:                    "bearer",
						BaseURL:                 gw.URL,
						Model:                   "org/other-default",
						Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
						DisableOneMillionSuffix: tc.disable1M,
					},
					KeySealed: key,
					Created:   expired,
					Updated:   expired,
					GatewayCatalog: &gatewayModelCatalog{
						SyncedAt: expired,
						Models:   []proto.ProviderModel{{ID: "org/other-default"}},
					},
				},
				StoredLauncher{
					ManagedLauncher: proto.ManagedLauncher{
						Name:    "backup-gw",
						Kind:    "launcher",
						API:     "messages",
						BaseURL: "https://backup.example.com",
						Model:   "org/backup-model",
						Models:  []proto.ProviderModel{{ID: "org/backup-model"}},
					},
					GatewayCatalog: &gatewayModelCatalog{
						SyncedAt: time.Now().UTC(),
						Models:   []proto.ProviderModel{{ID: "org/backup-model"}},
					},
				},
			)

			profile := &ModelProfile{ID: "scheduled", Tiers: map[string]ModelTier{
				"core": {
					CandidatePolicy: CandidatePolicyOrdered,
					Candidates: []TierCandidate{
						{Launcher: "sync-gw", Model: tc.candidate},
						{Launcher: "backup-gw", Model: "org/backup-model"},
					},
				},
			}}
			facts := TierFacts{Machine: "server", Profile: profile}
			if tc.keep {
				facts.Keep = &TierKeep{Prev: TaskDispatch{
					Tier: "core", Candidate: 0, Launcher: "sync-gw", Model: tc.candidate,
				}}
			}

			// Mirror scheduled tier resolution (schedule_tier.go) which binds WithSettingsMemo
			// for the entire pick call, pinning the pre-refresh managed snapshot in ctx.
			ctx := WithSettingsMemo(context.Background())
			if _, ok := s.ManagedNamed(ctx, "sync-gw"); !ok {
				t.Fatal("expected sync-gw in memoized managed launchers")
			}

			pick, err := s.PickTierCandidate(ctx, "core", facts)
			if err != nil {
				t.Fatalf("PickTierCandidate failed: %v", err)
			}
			if got := pick.Tier.First(); got.Launcher != tc.wantLauncher || got.Model != tc.wantModel {
				t.Fatalf("selected candidate = %+v, want %s / %s", got, tc.wantLauncher, tc.wantModel)
			}
		})
	}
}

func TestResolveLauncherModelValidatesNodeAliasesViaResolvedTarget(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.launcherList = []proto.Launcher{
		{Name: "alias-gw", Agent: "claude", Model: "org/claude-sonnet-4-6", Assistant: true},
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "gw-fast", Resolved: "org/claude-sonnet-4-6"},
				{ID: "gw-retired", Resolved: "org/retired-model", Default: true},
				{ID: "gw-1m-disabled", Resolved: "org/claude-sonnet-4-6[1m]", Default: true},
			},
		}, nil
	})
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:                    "alias-gw",
			Kind:                    "launcher",
			API:                     "messages",
			BaseURL:                 "https://gateway.example.com",
			Model:                   "org/claude-sonnet-4-6",
			Models:                  []proto.ProviderModel{{ID: "org/claude-sonnet-4-6"}},
			DisableOneMillionSuffix: true,
		},
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models:   []proto.ProviderModel{{ID: "org/claude-sonnet-4-6"}},
		},
	})

	for _, tc := range []struct {
		name      string
		query     string
		wantModel string
		wantOK    bool
	}{
		{name: "case-folded alias with listed resolved target", query: "GW-FAST", wantModel: "gw-fast", wantOK: true},
		{name: "routed prefix alias with listed resolved target", query: "passthrough/gw-fast", wantModel: "gw-fast", wantOK: true},
		{name: "case-folded alias with retired resolved target", query: "GW-RETIRED", wantModel: "", wantOK: false},
		{name: "routed prefix alias with retired resolved target", query: "passthrough/gw-retired", wantModel: "", wantOK: false},
		{name: "case-folded alias with disabled 1m resolved target", query: "GW-1M-DISABLED", wantModel: "", wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := s.ResolveLauncherModel(ctx, "server", "alias-gw", tc.query)
			if ok != tc.wantOK || got != tc.wantModel {
				t.Fatalf("ResolveLauncherModel(%q) = (%q, %v), want (%q, %v)", tc.query, got, ok, tc.wantModel, tc.wantOK)
			}

			params := map[string]any{"model": tc.query}
			if err := s.CheckSendLauncherFit(ctx, "server", "sess-1", "alias-gw", params, false, false, i18n.En); err != nil {
				t.Fatalf("CheckSendLauncherFit(%q) error = %v", tc.query, err)
			}
			gotParam, _ := params["model"].(string)
			if tc.wantOK && gotParam != tc.wantModel {
				t.Fatalf("CheckSendLauncherFit(%q) model = %q, want %q", tc.query, gotParam, tc.wantModel)
			}
			if !tc.wantOK && gotParam != "" {
				t.Fatalf("CheckSendLauncherFit(%q) kept disallowed alias %q, want cleared", tc.query, gotParam)
			}
		})
	}
}

func TestNodeAliasCatalogValidationProperties(outerT *testing.T) {
	s, f, _ := modelService(outerT)
	var curAgent, curAlias, curTarget string
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: curAgent,
			Models: []proto.AgentModel{
				{ID: curAlias, Resolved: curTarget, Default: true},
			},
		}, nil
	})

	rapid.Check(outerT, func(t *rapid.T) {
		catBase := rapid.SampledFrom([]string{"org/claude-sonnet-4-6", "vendor/gpt-5"}).Draw(t, "catBase")
		catSuffix := rapid.SampledFrom([]string{"", "[1m]"}).Draw(t, "catSuffix")
		catID := catBase + catSuffix

		targetMatchesBase := rapid.Bool().Draw(t, "targetMatchesBase")
		targetBase := catBase
		if !targetMatchesBase {
			targetBase = "org/retired-model"
		}
		targetSuffix := rapid.SampledFrom([]string{"", "[1m]"}).Draw(t, "targetSuffix")
		targetID := targetBase + targetSuffix

		aliasID := rapid.SampledFrom([]string{"gw-fast", "team-alias", "route-default"}).Draw(t, "aliasID")
		disable1M := rapid.Bool().Draw(t, "disable1M")
		api := rapid.SampledFrom([]string{"messages", "responses"}).Draw(t, "api")
		agent := "claude"
		if api == "responses" {
			agent = "codex"
		}
		queryKind := rapid.SampledFrom([]string{"upper", "routed"}).Draw(t, "queryKind")
		query := strings.ToUpper(aliasID)
		if queryKind == "routed" {
			query = "passthrough/" + aliasID
		}

		l := StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "prop-alias-gw",
				Kind:                    "launcher",
				Agent:                   agent,
				API:                     api,
				BaseURL:                 "https://gateway.example.com",
				Model:                   "org/other-default",
				Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
				DisableOneMillionSuffix: disable1M,
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: catID},
				},
			},
		}

		curAgent, curAlias, curTarget = agent, aliasID, targetID
		f.launcherList = []proto.Launcher{{Name: "prop-alias-gw", Agent: agent, Model: "org/other-default"}}
		putLaunchers(outerT, s, l)
		s.invalidateGatewayModelRows("prop-alias-gw")

		got, ok := s.ResolveLauncherModel(context.Background(), "server", "prop-alias-gw", query)
		_, targetUnlisted := UnlistedGatewayModel(l, targetID)
		wantOK := !targetUnlisted
		if ok != wantOK {
			t.Fatalf("ResolveLauncherModel(%q) = (%q, %v), want ok=%v (cat=%q target=%q api=%s disable1M=%v)",
				query, got, ok, wantOK, catID, targetID, api, disable1M)
		}
		if wantOK && got != aliasID {
			t.Fatalf("ResolveLauncherModel(%q) = %q, want declared alias %q", query, got, aliasID)
		}
	})
}
