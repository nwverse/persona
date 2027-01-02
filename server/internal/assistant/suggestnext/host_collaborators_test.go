package suggestnext

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestNilCollaboratorsFailClosed verifies that nil/zero Component, nil/typed-nil Host, omitted options,
// explicit nil options, explicit nil callbacks, and a nil-returning Models getter never panic and always
// fail closed to their conservative defaults.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	var typedNilHost *platformtest.FakeBase
	if New(typedNilHost).host != nil {
		t.Fatal("New(typedNilHost) did not normalize typed-nil Host to nil")
	}

	variants := []struct {
		name  string
		build func(t *testing.T) *Component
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
			name:  "typed_nil_host_omitted_options",
			build: func(*testing.T) *Component { var h *platformtest.FakeBase; return New(h) },
		},
		{
			name:  "omitted_options",
			build: func(t *testing.T) *Component { return New(platformtest.NewBase(t)) },
		},
		{
			name:  "explicit_nil_option",
			build: func(t *testing.T) *Component { return New(platformtest.NewBase(t), nil) },
		},
		{
			name: "explicit_nil_callbacks",
			build: func(t *testing.T) *Component {
				return New(platformtest.NewBase(t),
					WithTranscript(nil, nil, nil, nil),
					WithSessionPolicy(nil, nil, nil),
					WithModels(nil),
				)
			},
		},
		{
			name: "nil_returning_models_getter",
			build: func(t *testing.T) *Component {
				return New(platformtest.NewBase(t),
					WithModels(func() *models.Component { return nil }),
				)
			},
		},
	}

	items := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Please check the build."},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done.\n<closeout status=\"done\">\nnext: Ship it.\n</closeout>"},
	}
	truncatedItems := []proto.Item{
		{ID: "a1", Role: "assistant", Kind: proto.KindText, FullSize: 9999, Text: "Done..."},
	}
	sess := codexSession()
	sess.Status = proto.StatusDone

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.build(t)

			// Conservative fail-closed defaults on all 8 collaborators.
			if c.nextSuggestionsOn(ctx) {
				t.Fatal("nextSuggestionsOn = true, want false")
			}
			if c.sessionWatched("mac", "cx1") {
				t.Fatal("sessionWatched = true, want false")
			}
			if !c.turnFailed(sess) {
				t.Fatal("turnFailed = false, want true")
			}
			if mc := c.models(); mc != nil {
				t.Fatalf("models = %v, want nil", mc)
			}
			if _, err := c.fullItem(ctx, "mac", "cx1", "a1"); err == nil {
				t.Fatal("fullItem error = nil, want non-nil error")
			}
			if got := c.deliveryCloseout("<closeout status=\"done\">\nnext: Ship it.\n</closeout>"); got != "" {
				t.Fatalf("deliveryCloseout = %q, want empty", got)
			}
			if got := c.lastTurn(items); !reflect.DeepEqual(got, items) {
				t.Fatalf("lastTurn = %+v, want original items %+v", got, items)
			}
			// Safe no-op.
			c.publishSessions("mac")

			// Nil-safe Host accessors must never panic even on nil/zero Component or nil/typed-nil Host.
			c.hostLogf("probe %s", "ok")
			_ = c.hostHello(ctx)
			if c == nil || c.hostBase() == nil {
				if err := c.hostCall(ctx, "mac", assistantwire.DeviceSessionItems, nil, nil); err == nil {
					t.Fatal("hostCall with nil host returned nil error")
				}
			}

			// Public and internal entry points must fail closed without panicking.
			if c.fallbackModelEligible(ctx, "mac", sess) {
				t.Fatal("fallbackModelEligible = true, want false")
			}
			if c.TurnEnded("mac", sess) {
				t.Fatal("TurnEnded = true, want false when TurnFailed defaults true")
			}
			c.ObserveSession("mac", sess)
			if c.Drop("mac", "cx1") {
				t.Fatal("Drop = true, want false")
			}
			if got := c.Suggestions("mac"); len(got) != 0 {
				t.Fatalf("Suggestions = %+v, want empty", got)
			}
			c.OnCallEndForTest(nil)
			if got := c.ReportedStepForTest(ctx, "mac", "cx1", items); got != "" {
				t.Fatalf("ReportedStepForTest = %q, want empty", got)
			}
			if got := c.ReportedStepForTest(ctx, "mac", "cx1", truncatedItems); got != "" {
				t.Fatalf("ReportedStepForTest(truncated) = %q, want empty", got)
			}
			if got := c.makeModelSuggestion(ctx, "mac", "cx1", items); got != (Reply{}) {
				t.Fatalf("makeModelSuggestion = %+v, want zero Reply", got)
			}
			if _, ok := c.readSuggestionItems(ctx, "mac", "cx1", 1); ok && (c == nil || c.hostBase() == nil) {
				t.Fatal("readSuggestionItems succeeded on nil host")
			}
		})
	}
}

// TestNilModelsSkipsFallbackSafely verifies that when session policy and transcript collaborators are wired
// and eligible for fallback model generation, an unwired or nil-returning Models collaborator returns safely
// without panicking on PurposeModel.
func TestNilModelsSkipsFallbackSafely(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{name: "omitted_models_option", opt: nil},
		{name: "explicit_nil_models_fn", opt: WithModels(nil)},
		{name: "models_getter_returns_nil", opt: WithModels(func() *models.Component { return nil })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			base.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
				return dialogueItems("All green."), nil
			})
			var published int
			c := New(base,
				WithTranscript(
					func(items []proto.Item) []proto.Item { return items },
					func(context.Context, string, string, string) (proto.Item, error) {
						return proto.Item{}, errors.New("unused")
					},
					func(string) string { return "" },
					func(proto.Session) bool { return false },
				),
				WithSessionPolicy(
					func(string, string) bool { return true },
					func(context.Context) bool { return true },
					func(string) { published++ },
				),
				tc.opt,
			)
			ended := make(chan string, 2)
			c.OnCallEndForTest(func(_, _, text string) { ended <- text })

			sess := codexSession()
			sess.Status = proto.StatusDone
			if !c.TurnEnded("mac", sess) {
				t.Fatal("TurnEnded did not start")
			}
			if got := waitEnd(t, ended); got != "" {
				t.Fatalf("expected empty suggestion with nil models, got %q", got)
			}
			if published != 0 {
				t.Fatalf("published = %d, want 0", published)
			}
			if len(c.Suggestions("mac")) != 0 {
				t.Fatalf("stored suggestions = %+v, want empty", c.Suggestions("mac"))
			}
		})
	}
}

// TestTypedNilHostSafeEvenWithWiredCollaborators verifies that a Component built with a typed-nil Host and
// wired collaborators never panics when TurnEnded runs its async RPC/logging path.
func TestTypedNilHostSafeEvenWithWiredCollaborators(t *testing.T) {
	var typedNil *platformtest.FakeBase
	c := New(typedNil,
		WithTranscript(
			func(items []proto.Item) []proto.Item { return items },
			func(context.Context, string, string, string) (proto.Item, error) {
				return proto.Item{}, errors.New("unavailable")
			},
			func(string) string { return "" },
			func(proto.Session) bool { return false },
		),
		WithSessionPolicy(
			func(string, string) bool { return true },
			func(context.Context) bool { return true },
			func(string) {},
		),
	)
	ended := make(chan string, 2)
	c.OnCallEndForTest(func(_, _, text string) { ended <- text })

	sess := codexSession()
	sess.Status = proto.StatusDone
	if !c.TurnEnded("mac", sess) {
		t.Fatal("TurnEnded did not start")
	}
	if got := waitEnd(t, ended); got != "" {
		t.Fatalf("expected empty suggestion on typed-nil host, got %q", got)
	}
}

// TestWiredCollaboratorsDelegateDirectly verifies that all 8 collaborators wired via WithTranscript,
// WithSessionPolicy, and WithModels delegate directly with exact arguments and return values.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()

	var (
		lastTurnCalls         int
		fullItemArgs          [3]string
		deliveryCloseoutInput string
		turnFailedInput       string
		watchedArgs           [2]string
		enabledCalls          int
		publishedMachines     []string
		modelsCalls           int
	)

	h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
		writeOpenAISSE(w, "Run smoke tests")
	})

	fullReply := "Reviewed.\n<closeout status=\"done\">\nnext: Merge the PR.\n</closeout>"
	c := New(h.FakeBase,
		WithTranscript(
			func(items []proto.Item) []proto.Item {
				lastTurnCalls++
				if len(items) > 1 {
					return items[len(items)-1:]
				}
				return items
			},
			func(_ context.Context, machine, sid, id string) (proto.Item, error) {
				fullItemArgs = [3]string{machine, sid, id}
				return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: fullReply}, nil
			},
			func(text string) string {
				deliveryCloseoutInput = text
				if i := strings.LastIndex(text, "<closeout"); i >= 0 {
					return text[i:]
				}
				return ""
			},
			func(sess proto.Session) bool {
				turnFailedInput = sess.SessionID
				return sess.TurnError != ""
			},
		),
		WithSessionPolicy(
			func(machine, sid string) bool {
				watchedArgs = [2]string{machine, sid}
				return true
			},
			func(context.Context) bool {
				enabledCalls++
				return true
			},
			func(machine string) {
				publishedMachines = append(publishedMachines, machine)
			},
		),
		WithModels(func() *models.Component {
			modelsCalls++
			return h.mc
		}),
	)

	// Exercise LastTurn + FullItem + DeliveryCloseout via ReportedStepForTest on a truncated item.
	items := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Review the diff."},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, FullSize: 4096, Text: "Reviewed..."},
	}
	if got := c.ReportedStepForTest(ctx, "mac-1", "sid-1", items); got != "Merge the PR." {
		t.Fatalf("ReportedStepForTest = %q, want %q", got, "Merge the PR.")
	}
	if lastTurnCalls != 1 {
		t.Fatalf("lastTurnCalls = %d, want 1", lastTurnCalls)
	}
	if fullItemArgs != [3]string{"mac-1", "sid-1", "a1"} {
		t.Fatalf("fullItemArgs = %v, want [mac-1 sid-1 a1]", fullItemArgs)
	}
	if deliveryCloseoutInput != fullReply {
		t.Fatalf("deliveryCloseoutInput = %q, want %q", deliveryCloseoutInput, fullReply)
	}

	// Exercise TurnFailed + SessionWatched + NextSuggestionsOn + Models + PublishSessions end-to-end.
	h.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
		return dialogueItems("Tests passed."), nil
	})
	ended := make(chan string, 2)
	c.OnCallEndForTest(func(_, _, text string) { ended <- text })

	sess := codexSession()
	sess.SessionID = "sid-2"
	sess.Status = proto.StatusDone
	if !c.TurnEnded("mac-2", sess) {
		t.Fatal("TurnEnded did not start")
	}
	if got := waitEnd(t, ended); got != "Run smoke tests" {
		t.Fatalf("fallback suggestion = %q, want %q", got, "Run smoke tests")
	}
	if turnFailedInput != "sid-2" {
		t.Fatalf("turnFailedInput = %q, want %q", turnFailedInput, "sid-2")
	}
	if watchedArgs != [2]string{"mac-2", "sid-2"} {
		t.Fatalf("watchedArgs = %v, want [mac-2 sid-2]", watchedArgs)
	}
	if enabledCalls == 0 {
		t.Fatal("enabled callback was not called")
	}
	if modelsCalls != 1 || modelHits.Load() != 1 {
		t.Fatalf("modelsCalls=%d modelHits=%d, want 1 and 1", modelsCalls, modelHits.Load())
	}
	if !reflect.DeepEqual(publishedMachines, []string{"mac-2"}) {
		t.Fatalf("publishedMachines = %v, want [mac-2]", publishedMachines)
	}
}
