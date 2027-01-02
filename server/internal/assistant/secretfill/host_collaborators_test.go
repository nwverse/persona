package secretfill

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type panicOnNilNodes struct {
	announced map[string]map[string]bool
}

func (p *panicOnNilNodes) NodeAnnounced(id, capability string) bool {
	return p.announced[id][capability]
}

// TestNilCollaboratorsFailClosed verifies that omitting Options, passing nil Options/callbacks,
// returning nil from getters, or returning typed-nil Nodes/Secrets never panics and fails closed
// across Ready, NodeMissing, Fact, and Approve.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	reachable := assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true}

	newBase := func(t *testing.T) *platformtest.FakeBase {
		t.Helper()
		b := platformtest.NewBase(t)
		b.SetHello(assistantwire.Hello{SecretHandoffGate: true})
		b.SetDevices(reachable)
		return b
	}

	variants := []struct {
		name      string
		build     func(t *testing.T) *Component
		expectHub bool // true when Host has SecretHandoffGate=true
	}{
		{
			name:  "nil_component",
			build: func(*testing.T) *Component { return nil },
		},
		{
			name:  "zero_component",
			build: func(*testing.T) *Component { return &Component{} },
		},
		{
			name:  "nil_host_omitted_options",
			build: func(*testing.T) *Component { return New(nil) },
		},
		{
			name:      "omitted_options",
			build:     func(t *testing.T) *Component { return New(newBase(t)) },
			expectHub: true,
		},
		{
			name:      "explicit_nil_option",
			build:     func(t *testing.T) *Component { return New(newBase(t), nil) },
			expectHub: true,
		},
		{
			name: "explicit_nil_callbacks",
			build: func(t *testing.T) *Component {
				return New(newBase(t),
					WithNodes(nil, nil),
					WithSecrets(nil),
					WithApproval(nil, nil, nil, nil),
					WithCardWaits(nil, nil),
				)
			},
			expectHub: true,
		},
		{
			name: "nil_returning_getters_and_non_positive_waits",
			build: func(t *testing.T) *Component {
				return New(newBase(t),
					WithNodes(func() Nodes { return nil }, func(string) bool { return true }),
					WithSecrets(func() Secrets { return nil }),
					WithApproval(nil, nil, nil, func(string) func(time.Duration) string { return nil }),
					WithCardWaits(func() time.Duration { return -time.Second }, func() time.Duration { return 0 }),
				)
			},
			expectHub: true,
		},
		{
			name: "typed_nil_nodes_and_secrets",
			build: func(t *testing.T) *Component {
				var typedNilNodes *panicOnNilNodes
				var typedNilSecrets *fakeSecrets
				return New(newBase(t),
					WithNodes(func() Nodes { return typedNilNodes }, func(string) bool { return true }),
					WithSecrets(func() Secrets { return typedNilSecrets }),
					WithApproval(nil, nil, nil, nil),
					WithCardWaits(nil, nil),
				)
			},
			expectHub: true,
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.build(t)

			if c.physicalNodes() != nil {
				t.Fatal("physicalNodes() != nil, want nil")
			}
			if c.fillSecrets() != nil {
				t.Fatal("fillSecrets() != nil, want nil")
			}
			if c.handoffUserTurn(ctx, "server", "s1") {
				t.Fatal("handoffUserTurn must fail closed (false) when unwired")
			}
			if _, err := c.askSecretForm(ctx, proto.Interaction{ID: "ix_test"}); !errors.Is(err, errApprovalUnavailable) {
				t.Fatalf("askSecretForm = %v, want errApprovalUnavailable", err)
			}
			if dev, always, ok := c.takeHandoffClaim("ix_test"); dev != "" || always || ok {
				t.Fatalf("takeHandoffClaim = (%q, %v, %v), want (\"\", false, false)", dev, always, ok)
			}
			if msg := c.takeHandoffPush("ix_test")(5 * time.Second); !strings.Contains(msg, "expired") {
				t.Fatalf("takeHandoffPush default message = %q, want expired notice", msg)
			}
			if c.ownerCardMaxWait() != 0 || c.handoffCardWait() != 0 {
				t.Fatalf("waits = (%v, %v), want (0, 0)", c.ownerCardMaxWait(), c.handoffCardWait())
			}

			// Ready must refuse without panicking.
			err := c.Ready(ctx, "box")
			if err == nil {
				t.Fatal("Ready succeeded with nil/unwired collaborators, want error")
			}
			if tc.expectHub && !strings.Contains(err.Error(), "not connected by this manager") {
				t.Fatalf("Ready = %v, want not connected by this manager", err)
			}
			if !tc.expectHub && !strings.Contains(err.Error(), "older than secret hand-offs") {
				t.Fatalf("Ready without hub gate = %v, want hub gate refusal", err)
			}

			// NodeMissing with typed-nil Nodes must not panic.
			var typedNilNodes *panicOnNilNodes
			if err := c.NodeMissing(ctx, "box", typedNilNodes, "filled"); err == nil {
				t.Fatal("NodeMissing returned nil error")
			}

			// Fact must fail closed as not_connected_by_this_manager for reachable device.
			if got, want := c.Fact(reachable), placement.ExplainedFact(false, "not_connected_by_this_manager"); !reflect.DeepEqual(got, want) {
				t.Fatalf("Fact = %+v, want %+v", got, want)
			}

			// Approve must refuse with no secret providers before touching any approval path.
			by, answer, err := c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
			if by != "" || answer != "" || err == nil || err.Error() != "this manager has no secret providers" {
				t.Fatalf("Approve = (%q, %q, %v), want no secret providers error", by, answer, err)
			}
		})
	}

	t.Run("unwired_handoffUserTurn_never_bypasses_card_even_when_rules_cover_all_items", func(t *testing.T) {
		fs := &fakeSecrets{
			providers: map[string]extension.SecretProvider{testItem: {Extension: "example-vault"}},
			covered:   map[[3]string]bool{{testItem, testSite, "box"}: true},
		}
		c := New(newBase(t), WithSecrets(func() Secrets { return fs }))
		by, answer, err := c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
		if by != "" || answer != "" || !errors.Is(err, errApprovalUnavailable) {
			t.Fatalf("Approve = (%q, %q, %v), want errApprovalUnavailable", by, answer, err)
		}
		if len(fs.asked) != 0 {
			t.Fatalf("FillRuleCovers consulted despite unwired handoffUserTurn: %v", fs.asked)
		}
	})

	t.Run("unwired_takeClaim_refuses_unvouched_approval_even_when_card_allows", func(t *testing.T) {
		fs := &fakeSecrets{
			providers: map[string]extension.SecretProvider{testItem: {Extension: "example-vault"}},
		}
		c := New(newBase(t),
			WithSecrets(func() Secrets { return fs }),
			WithApproval(
				nil,
				func(context.Context, proto.Interaction) (proto.Resolution, error) {
					return proto.Resolution{Allow: ptr(true), Always: true}, nil
				},
				nil, // takeClaim omitted: must never vouch
				nil,
			),
			WithCardWaits(func() time.Duration { return time.Hour }, func() time.Duration { return time.Minute }),
		)
		by, answer, err := c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
		if err != nil || by != "" || !strings.Contains(answer, "not approved on iPhone or the web") {
			t.Fatalf("Approve = (%q, %q, %v), want unvouched refusal", by, answer, err)
		}
		if len(fs.added) != 0 {
			t.Fatalf("Always rules saved despite unvouched approval: %+v", fs.added)
		}
	})

	t.Run("nil_takePush_or_nil_returned_formatter_expires_without_panic", func(t *testing.T) {
		for _, takePush := range []func(string) func(time.Duration) string{
			nil,
			func(string) func(time.Duration) string { return nil },
		} {
			fs := &fakeSecrets{
				providers: map[string]extension.SecretProvider{testItem: {Extension: "example-vault"}},
			}
			c := New(newBase(t),
				WithSecrets(func() Secrets { return fs }),
				WithApproval(
					nil,
					func(context.Context, proto.Interaction) (proto.Resolution, error) {
						return proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, nil
					},
					nil,
					takePush,
				),
			)
			by, answer, err := c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
			if err != nil || by != "" || !strings.Contains(answer, "fill card expired unanswered") || !strings.Contains(answer, "Nothing was filled.") {
				t.Fatalf("Approve expired = (%q, %q, %v), want safe default expiry answer", by, answer, err)
			}
		}
	})
}

// TestWiredCollaboratorsDelegateDirectly verifies that all construction Options delegate directly
// and that card-wait closures read mutable wait values lazily on every Approve call.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{SecretHandoffGate: true})
	reachable := assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true}
	base.SetDevices(reachable)

	nodes := fakeNodes{"box": {nodeproto.BrowserSecretFill: true, nodeproto.NodeResume: true}}
	fs := &fakeSecrets{
		providers: map[string]extension.SecretProvider{testItem: {Extension: "example-vault", Name: "Example Vault"}},
	}

	ownerWait := 2 * time.Hour
	handoffWait := 5 * time.Minute
	var asked []proto.Interaction
	var events []string

	c := New(base,
		WithNodes(
			func() Nodes { events = append(events, "nodes"); return nodes },
			func(machine string) bool { events = append(events, "knows:"+machine); return machine == "box" },
		),
		WithSecrets(func() Secrets { events = append(events, "secrets"); return fs }),
		WithApproval(
			func(_ context.Context, machine, self string) bool {
				events = append(events, "turn:"+machine+"/"+self)
				return false
			},
			func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
				events = append(events, "ask:"+ix.ID)
				asked = append(asked, ix)
				return proto.Resolution{Allow: ptr(true)}, nil
			},
			func(id string) (string, bool, bool) {
				events = append(events, "claim:"+id)
				return "phone-7", false, true
			},
			func(id string) func(time.Duration) string {
				events = append(events, "push:"+id)
				return func(time.Duration) string { return "custom hand-off card expired" }
			},
		),
		WithCardWaits(
			func() time.Duration { return ownerWait },
			func() time.Duration { return handoffWait },
		),
	)

	if err := c.Ready(ctx, "box"); err != nil {
		t.Fatalf("Ready = %v, want nil", err)
	}
	if got := c.Fact(reachable); !reflect.DeepEqual(got, placement.KnownFact(true)) {
		t.Fatalf("Fact = %+v, want KnownFact(true)", got)
	}

	by, answer, err := c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
	if err != nil || by != "device:phone-7" || answer != "" {
		t.Fatalf("first Approve = (%q, %q, %v)", by, answer, err)
	}
	if len(asked) != 1 {
		t.Fatalf("asked = %d, want 1", len(asked))
	}
	if got := asked[0].ExpiresAt.Sub(asked[0].CreatedAt); got != 2*time.Hour {
		t.Fatalf("first ExpiresAt-CreatedAt = %v, want 2h", got)
	}
	if asked[0].SeenTTLSeconds != 300 {
		t.Fatalf("first SeenTTLSeconds = %d, want 300", asked[0].SeenTTLSeconds)
	}

	// Mutate package-style wait variables after Component construction; next Approve must see live values.
	ownerWait = 45 * time.Second
	handoffWait = 12*time.Second + 250*time.Millisecond

	by, answer, err = c.Approve(ctx, "server", "s1", "box", testSite, []string{testItem}, testCard())
	if err != nil || by != "device:phone-7" || answer != "" {
		t.Fatalf("second Approve = (%q, %q, %v)", by, answer, err)
	}
	if len(asked) != 2 {
		t.Fatalf("asked = %d, want 2", len(asked))
	}
	if got := asked[1].ExpiresAt.Sub(asked[1].CreatedAt); got != 45*time.Second {
		t.Fatalf("second ExpiresAt-CreatedAt = %v, want 45s", got)
	}
	if asked[1].SeenTTLSeconds != 13 {
		t.Fatalf("second SeenTTLSeconds = %d, want 13", asked[1].SeenTTLSeconds)
	}

	wantPrefix := []string{"nodes", "knows:box", "nodes", "knows:box", "secrets", "turn:server/s1", "ask:" + asked[0].ID, "claim:" + asked[0].ID, "push:" + asked[0].ID}
	if !slices.Equal(events[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("events = %v, want prefix %v", events, wantPrefix)
	}
}
