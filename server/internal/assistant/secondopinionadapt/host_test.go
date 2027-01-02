package secondopinionadapt_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubDevices struct {
	ports.Devices
	summaries map[string]devices.Summary
	connected []string
}

func (s stubDevices) Summary(id string) (devices.Summary, bool) {
	v, ok := s.summaries[id]
	return v, ok
}

func (s stubDevices) ConnectedNodeIDs() []string { return s.connected }

func (s stubDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("not implemented")
}

type stubTrust struct {
	pending []string
	err     error
}

func (s stubTrust) PendingMachineIDs(context.Context) ([]string, error) { return s.pending, s.err }

// TestNilCollaboratorsFailClosed verifies that omitting WithCollaborators / WithClock or wiring nil / nil-returning
// getters never panics and fails closed on every settings, model, fleet, and node-call boundary.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	newBaseHost := func(t *testing.T, serverURL string) *fakeHost {
		t.Helper()
		h := newFakeHost(t, serverURL)
		h.plans["plan"] = assistantwire.SecondOpinionPlanInput{
			PlanID:      "plan",
			DirectionID: "project",
			Tasks:       []assistantwire.SecondOpinionPlanTaskInput{{Prompt: "Project plan"}},
		}
		h.decisions["decision"] = assistantwire.SecondOpinionDecisionInput{
			TodoID:      "decision",
			DirectionID: "project",
			AskedAt:     h.now,
			Question:    "Proceed?",
		}
		h.worktrees["local:agent"] = assistantwire.SecondOpinionSessionWorktree{MachineID: "local", Cwd: "/checkout"}
		h.identities["/checkout"] = proto.RepositoryIdentity{IsRepo: true, Origin: "example.com/team/project", Root: "/checkout"}
		h.trackedRes = proto.WorktreeReadTrackedResult{
			Origin: "example.com/team/project",
			Root:   "/checkout",
			Files:  []proto.WorktreeTrackedFile{reviewFile("file.txt", "tracked evidence")},
		}
		return h
	}

	cases := []struct {
		name string
		opts []secondopinionadapt.Option
	}{
		{name: "no_options", opts: nil},
		{name: "nil_option", opts: []secondopinionadapt.Option{nil}},
		{name: "all_nil_collaborators", opts: []secondopinionadapt.Option{
			secondopinionadapt.WithCollaborators(nil, nil, nil, nil, nil),
			secondopinionadapt.WithClock(nil),
		}},
		{name: "nil_returning_getters", opts: []secondopinionadapt.Option{
			secondopinionadapt.WithCollaborators(
				func() secondopinionadapt.Settings { return nil },
				func() *models.Component { return nil },
				func() ports.Devices { return nil },
				func() secondopinionadapt.PendingMachines { return nil },
				nil,
			),
			secondopinionadapt.WithClock(func() time.Time { return time.Time{} }),
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBaseHost(t, "http://127.0.0.1:1")
			client := secondopinionadapt.NewClient(h, tc.opts...)

			// SavePolicy must fail closed with review_unavailable when settings collaborator is nil.
			_, err := client.SavePolicy(ctx, assistantwire.SecondOpinionPolicy{DailyLimit: 5})
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != "review_unavailable" {
				t.Fatalf("SavePolicy with nil settings = %v, want review_unavailable", err)
			}

			// RunScopedReview must fail closed with review_unavailable when models collaborator is nil.
			_, err = client.RunScopedReview(ctx, "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, reviewRequest(), activeReview)
			requireReviewError(t, err, "review_unavailable")

			// RecordPlanOutcome / RecordDecisionOutcome must not panic with nil collaborators.
			client.RecordPlanOutcome(ctx, "plan", assistantwire.SecondOpinionActionApprovedAsIs, "sha256:abc")
			client.RecordDecisionOutcome(ctx, "decision", assistantwire.SecondOpinionActionApprovedAsIs, "sha256:abc")
		})
	}

	t.Run("nil_settings_with_valid_models_fails_closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("unexpected model call when settings store is nil")
		}))
		t.Cleanup(srv.Close)
		h := newBaseHost(t, srv.URL)
		client := secondopinionadapt.NewClient(h, secondopinionadapt.WithCollaborators(
			func() secondopinionadapt.Settings { return nil },
			func() *models.Component { return h.modelsComp },
			nil,
			nil,
			h.nodeCall,
		))
		_, err := client.RunScopedReview(ctx, "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, reviewRequest(), activeReview)
		requireReviewError(t, err, "review_unavailable")
	})

	t.Run("nil_nodeCall_rejects_context_files_fail_closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("unexpected model call when nodeCall is nil")
		}))
		t.Cleanup(srv.Close)
		h := newBaseHost(t, srv.URL)
		client := secondopinionadapt.NewClient(h,
			secondopinionadapt.WithCollaborators(
				func() secondopinionadapt.Settings { return h },
				func() *models.Component { return h.modelsComp },
				nil,
				nil,
				nil,
			),
			secondopinionadapt.WithClock(func() time.Time { return h.now }),
		)
		if _, err := client.SavePolicy(ctx, assistantwire.SecondOpinionPolicy{
			DailyLimit:            2,
			ProviderRepoAllowlist: map[string][]string{h.binding.Provider: {"example.com/team/project"}},
		}); err != nil {
			t.Fatal(err)
		}
		_, err := client.RunScopedReview(ctx, "local", "agent", false, wire.ReviewSource{TodoID: "decision", ContextFiles: []string{"file.txt"}}, reviewRequest(), activeReview)
		requireReviewError(t, err, "permission_denied")
	})

	t.Run("nil_fleet_rejects_via_machine_review_fail_closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"should not run"}]}`)
		}))
		t.Cleanup(srv.Close)
		h := newBaseHost(t, srv.URL)
		// Configure a ViaMachine launcher so isolatedreview requires a trusted Fleet.
		launchers := []models.StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "messages",
				Name:    "reviewer",
				BaseURL: srv.URL,
				Model:   "review-model",
			},
			ViaMachine: "remote-box",
			KeySealed:  h.sealedKey,
		}}
		if err := h.modelsStore.PutSetting(ctx, models.LaunchersManagedKey, launchers); err != nil {
			t.Fatal(err)
		}
		mc := models.New(fakeModelsHost{base: h.modelsBase})
		mc.SetModelsSecret(h.modelsKey)

		// With nil devices/trust (and with non-nil devices + nil trust), fleet() is nil so ViaMachine fails closed.
		for _, tc := range []struct {
			name string
			devs func() ports.Devices
			tr   func() secondopinionadapt.PendingMachines
		}{
			{"nil_devices_and_trust", nil, nil},
			{"devices_without_trust", func() ports.Devices {
				return stubDevices{
					summaries: map[string]devices.Summary{"remote-box": {ID: "remote-box"}},
					connected: []string{"remote-box"},
				}
			}, func() secondopinionadapt.PendingMachines { return nil }},
			{"pending_machine_rejected", func() ports.Devices {
				return stubDevices{
					summaries: map[string]devices.Summary{"remote-box": {ID: "remote-box"}},
					connected: []string{"remote-box"},
				}
			}, func() secondopinionadapt.PendingMachines { return stubTrust{pending: []string{"remote-box"}} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := secondopinionadapt.NewClient(h,
					secondopinionadapt.WithCollaborators(
						func() secondopinionadapt.Settings { return h },
						func() *models.Component { return mc },
						tc.devs,
						tc.tr,
						h.nodeCall,
					),
					secondopinionadapt.WithClock(func() time.Time { return h.now }),
				)
				_, err := client.RunScopedReview(ctx, "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, reviewRequest(), activeReview)
				requireReviewError(t, err, "review_unavailable")
			})
		}
	})
}
