package webpublishadapt_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
)

type stubDevices struct {
	ports.Devices
	aliases map[string]string
}

func (s stubDevices) Canonical(id string) string {
	if mapped, ok := s.aliases[id]; ok {
		return mapped
	}
	return id
}

type stubPhysical struct {
	summaries map[string]devices.Summary
}

func (s stubPhysical) Has(id string) bool { _, ok := s.summaries[id]; return ok }
func (s stubPhysical) Canonical(id string) string {
	return id
}
func (s stubPhysical) Summary(id string) (devices.Summary, bool) {
	v, ok := s.summaries[id]
	return v, ok
}
func (s stubPhysical) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(s.summaries))
	for _, v := range s.summaries {
		out = append(out, v)
	}
	return out
}
func (s stubPhysical) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, nil
}

// TestNilCollaboratorsFailClosed verifies that omitting WithCollaborators / WithClock or wiring nil / nil-returning
// getters never panics and fails closed on every trust, view-read, target-machine, and node-call boundary.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	caller := assistantwire.WebPublishCaller{MachineID: "m1", SessionID: "c1"}

	baseOpts := func(hub *fakeHubClient) []webpublishadapt.Option {
		return []webpublishadapt.Option{
			webpublishadapt.WithAssistantID(func() string { return assistantwire.AssistantID }),
			webpublishadapt.WithHubClient(func() webpublishadapt.HubClient { return hub }),
		}
	}

	cases := []struct {
		name string
		opts func(*fakeHubClient) []webpublishadapt.Option
	}{
		{
			name: "no_options",
			opts: func(*fakeHubClient) []webpublishadapt.Option { return nil },
		},
		{
			name: "nil_option",
			opts: func(*fakeHubClient) []webpublishadapt.Option { return []webpublishadapt.Option{nil} },
		},
		{
			name: "all_nil_collaborators",
			opts: func(hub *fakeHubClient) []webpublishadapt.Option {
				return append(baseOpts(hub),
					webpublishadapt.WithCollaborators(nil, nil, nil, nil, nil),
					webpublishadapt.WithPhysicalDevices(nil),
					webpublishadapt.WithClock(nil),
				)
			},
		},
		{
			name: "nil_returning_getters",
			opts: func(hub *fakeHubClient) []webpublishadapt.Option {
				return append(baseOpts(hub),
					webpublishadapt.WithCollaborators(
						func() webpublishadapt.ViewHTMLReader { return nil },
						func() ports.Devices { return nil },
						func() webpublishadapt.LogicalRootLookup { return nil },
						nil,
						nil,
					),
					webpublishadapt.WithPhysicalDevices(func() filetransfer.Physical { return nil }),
					webpublishadapt.WithClock(func() time.Time { return time.Time{} }),
				)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHubClient()
			host := newFakeHost(hub)
			p := webpublishadapt.NewPort(host, tc.opts(hub)...)

			// Missing machineTrust must refuse caller authorization fail-closed before touching Hub.
			if p.CanDraft(ctx, caller) {
				t.Fatal("CanDraft = true with nil machineTrust; want false (fail-closed)")
			}
			for _, req := range []assistantwire.WebPublishRequest{
				{Title: "Draft", HTML: "<html><body>hi</body></html>"},
				{Action: assistantwire.WebPublishActionList},
				{Action: assistantwire.WebPublishActionStateSet, TargetArtifactID: "art_1", Scope: assistantwire.ArtifactStateScopeMine, Key: "k", Value: assistantwire.ArtifactStateValue(`1`)},
				{Action: assistantwire.WebPublishActionGuestAppend, TargetArtifactID: "art_1", GuestAppend: assistantwire.WebPublishSwitchOff},
			} {
				_, err := p.Execute(ctx, caller, req)
				if err == nil || !strings.Contains(err.Error(), "not trusted") {
					t.Fatalf("Execute(action=%q) err = %v; want fail-closed trust refusal", req.Action, err)
				}
			}
			if len(hub.order) != 0 {
				t.Fatalf("nil machineTrust must not invoke hub RPCs, got %v", hub.order)
			}
		})
	}

	t.Run("missing_views_rejects_from_view_fail_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			viewsOf func() webpublishadapt.ViewHTMLReader
		}{
			{name: "nil_func", viewsOf: nil},
			{name: "nil_reader", viewsOf: func() webpublishadapt.ViewHTMLReader { return nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub := newFakeHubClient()
				host := newFakeHost(hub)
				p := webpublishadapt.NewPort(host, append(baseOpts(hub),
					webpublishadapt.WithCollaborators(tc.viewsOf, nil, nil, func(context.Context, string) error { return nil }, nil),
				)...)
				_, err := p.Execute(ctx, caller, assistantwire.WebPublishRequest{
					FromView: &assistantwire.WebPublishFromView{ID: "view_01", Version: 1},
				})
				if err == nil || !strings.Contains(err.Error(), "live view reader unavailable") {
					t.Fatalf("from_view with %s = %v; want live view reader unavailable", tc.name, err)
				}
				if len(hub.order) != 0 {
					t.Fatalf("failed from_view must not submit to hub, got %v", hub.order)
				}
			})
		}
	})

	t.Run("missing_nodeCall_rejects_source_path_fail_closed", func(t *testing.T) {
		hub := newFakeHubClient()
		host := newFakeHost(hub)
		p := webpublishadapt.NewPort(host, append(baseOpts(hub),
			webpublishadapt.WithCollaborators(nil, nil, nil, func(context.Context, string) error { return nil }, nil),
		)...)
		_, err := p.Execute(ctx, caller, assistantwire.WebPublishRequest{
			Title:      "Site",
			SourcePath: "~/site/index.html",
		})
		if err == nil || !strings.Contains(err.Error(), "node call unavailable") {
			t.Fatalf("source_path with nil nodeCall = %v; want node call unavailable", err)
		}
		if len(hub.order) != 0 {
			t.Fatalf("failed source_path must not submit to hub, got %v", hub.order)
		}
	})

	t.Run("missing_physical_devices_rejects_explicit_machine_source_path", func(t *testing.T) {
		hub := newFakeHubClient()
		host := newFakeHost(hub)
		host.devices = []assistantwire.Device{{ID: "m2", Name: "Build Box", Online: true}}
		p := webpublishadapt.NewPort(host, append(baseOpts(hub),
			webpublishadapt.WithCollaborators(
				nil,
				func() ports.Devices { return stubDevices{aliases: map[string]string{"old-m1": "m1"}} },
				func() webpublishadapt.LogicalRootLookup { return nil },
				func(context.Context, string) error { return nil },
				host.nodeCall,
			),
		)...)
		_, err := p.Execute(ctx, assistantwire.WebPublishCaller{MachineID: "old-m1", SessionID: "c1"}, assistantwire.WebPublishRequest{
			Title:      "Site",
			Machine:    "Build Box",
			SourcePath: "~/site/index.html",
		})
		if err == nil || !strings.Contains(err.Error(), "physical devices unavailable") {
			t.Fatalf("explicit machine with nil physical devices = %v; want physical devices unavailable", err)
		}
	})

	t.Run("untrusted_explicit_target_machine_fails_closed", func(t *testing.T) {
		hub := newFakeHubClient()
		host := newFakeHost(hub)
		host.devices = []assistantwire.Device{
			{ID: "m1", Name: "Work Laptop", Online: true},
			{ID: "m2", Name: "Pending Box", Online: true},
		}
		phys := stubPhysical{summaries: map[string]devices.Summary{
			"m1": {ID: "m1", Name: "Work Laptop", Online: true},
			"m2": {ID: "m2", Name: "Pending Box", Online: true},
		}}
		p := webpublishadapt.NewPort(host, append(baseOpts(hub),
			webpublishadapt.WithPhysicalDevices(func() filetransfer.Physical { return phys }),
			webpublishadapt.WithCollaborators(
				nil,
				nil,
				nil,
				func(_ context.Context, id string) error {
					if id == "m2" {
						return errors.New("pending machine")
					}
					return nil
				},
				host.nodeCall,
			),
		)...)
		_, err := p.Execute(ctx, caller, assistantwire.WebPublishRequest{
			Title:      "Site",
			Machine:    "Pending Box",
			SourcePath: "~/site/index.html",
		})
		if err == nil || !strings.Contains(err.Error(), "not confirmed yet") {
			t.Fatalf("untrusted target machine = %v; want not confirmed yet", err)
		}
	})
}
