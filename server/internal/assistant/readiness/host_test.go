package readiness

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, no main conversation, no fleet and no models
// behind it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

func (fakeHost) MainChat(context.Context) (machine, conversation string, replaced bool) {
	return "", "", false
}

func (fakeHost) MainSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (fakeHost) PendingAssistantMachine(context.Context) (assistantwire.Device, bool) {
	return assistantwire.Device{}, false
}

func (fakeHost) SendModel(context.Context, string, string, map[string]any, i18n.Lang) error {
	return nil
}

var _ Host = fakeHost{}

// The component is made from a Host alone, serves its two routes on it, and keeps the user's "Later" in the Host's
// store: a dismiss without a body dismisses, one that says false takes it back.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"GET /api/v1/assistant/readiness", "POST /api/v1/assistant/readiness/dismiss"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	dismiss := base.Route("POST /api/v1/assistant/readiness/dismiss")
	for _, tc := range []struct {
		body string
		want bool
	}{{"", true}, {`{"dismissed":false}`, false}, {`{"dismissed":true}`, true}} {
		w := httptest.NewRecorder()
		dismiss(w, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/readiness/dismiss", strings.NewReader(tc.body)))
		if w.Code != http.StatusOK {
			t.Fatalf("dismiss %q: %d %s", tc.body, w.Code, w.Body)
		}
		rec := New(fakeHost{base}).RecordNow(context.Background()) // read again from the store, not the component's copy
		if rec.Dismissed != tc.want || (rec.DismissedAt != nil) != tc.want {
			t.Fatalf("dismiss %q: kept %+v", tc.body, rec)
		}
	}
}

type failClosedHost struct {
	fakeHost
	machine      string
	conversation string
}

func (h failClosedHost) MainChat(context.Context) (string, string, bool) {
	return h.machine, h.conversation, false
}

// TestNilCollaboratorsFailClosed locks down every collaborator wired via WithCollaborators when options are omitted,
// nil, or backed by nil-returning getters, and verifies that dynamic historyTimeout getters take effect live.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name string
		opts []Option
	}{
		{name: "no_options"},
		{name: "nil_option", opts: []Option{nil}},
		{name: "all_nil_args", opts: []Option{WithCollaborators(nil, nil, nil)}},
		{name: "nil_returning_getters", opts: []Option{WithCollaborators(
			func() *models.Component { return nil },
			func() time.Duration { return 0 },
			func() NodeAnnouncer { return nil },
		)}},
		{name: "negative_timeout_getter", opts: []Option{WithCollaborators(
			func() *models.Component { return nil },
			func() time.Duration { return -time.Second },
			func() NodeAnnouncer { return nil },
		)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			h := failClosedHost{fakeHost: fakeHost{base}, machine: "mac", conversation: "m1"}
			c := New(h, tc.opts...)

			if got := c.historyTimeout(); got != defaultHistoryTimeout {
				t.Fatalf("historyTimeout() = %v, want %v", got, defaultHistoryTimeout)
			}
			if c.nodeAnnounced("mac", nodeproto.AssistantToolSearchFallback) {
				t.Fatal("nodeAnnounced should fail closed as false")
			}
			if got := c.mainLauncherNow(ctx); got != "" {
				t.Fatalf("mainLauncherNow = %q, want empty", got)
			}
			if got := c.requestCtxLang(ctx); got == "" {
				t.Fatal("requestCtxLang returned empty language")
			}
			if got := c.requestCtxLang(i18n.With(ctx, i18n.Ja)); got != i18n.Ja {
				t.Fatalf("requestCtxLang(ja) = %q, want %q", got, i18n.Ja)
			}

			// Models-dependent helpers fail closed without panicking.
			c.invalidateLauncherListCache("mac")
			if err := c.launcherScopeErr(ctx, "mac", "claude"); err != nil {
				t.Fatalf("launcherScopeErr = %v, want nil", err)
			}
			if _, ok := c.launcherHealth(ctx, "mac", "claude"); ok {
				t.Fatal("launcherHealth should report ok=false")
			}
			if _, ok := c.launcherUnusable(ctx, "mac", "claude"); ok {
				t.Fatal("launcherUnusable should report ok=false")
			}
			if _, limited := c.modelQuotaUnavailable(ctx, "mac", "agy", "m"); limited {
				t.Fatal("modelQuotaUnavailable should report false")
			}
			if c.agyDefaultModelExhausted(ctx, "mac", "agy", "agy") {
				t.Fatal("agyDefaultModelExhausted should report false")
			}
			if _, ok := c.modelPickOf(ctx, "mac", "m1"); ok {
				t.Fatal("modelPickOf should report ok=false")
			}
			if _, err := c.resolveModel(ctx, models.PurposeMain); !errors.Is(err, errModelsUnavailable) {
				t.Fatalf("resolveModel err = %v, want %v", err, errModelsUnavailable)
			}
			if _, fp := c.readinessModelScope(ctx, "claude"); fp != "" {
				t.Fatalf("readinessModelScope fingerprint = %q, want empty", fp)
			}
			if _, state := c.readinessLauncher(ctx, "mac", "claude"); state != launcherUnknownHere {
				t.Fatalf("readinessLauncher state = %d, want launcherUnknownHere", state)
			}
			if others, desktop := c.signedOutOptions(ctx, "mac", "claude"); others != 0 || desktop {
				t.Fatalf("signedOutOptions = (%d, %v), want (0, false)", others, desktop)
			}
			if _, err := c.readinessProbeTarget(ctx, "mac", ""); !errors.Is(err, errModelsUnavailable) {
				t.Fatalf("readinessProbeTarget(new) err = %v, want %v", err, errModelsUnavailable)
			}
			if _, err := c.readinessProbeTarget(ctx, "mac", "m1"); err != nil {
				t.Fatalf("readinessProbeTarget(existing) err = %v, want nil", err)
			}
			if c.readinessReplySucceeded(ctx, "mac", "claude", proto.Session{
				SessionID: "m1",
				Launcher:  "claude",
				Model:     "claude-sonnet",
				Status:    proto.StatusDone,
				State:     proto.StateIdle,
				LastText:  "ok",
				UpdatedAt: time.Now(),
			}, assistantwire.ModelBinding{Provider: "launcher.claude"}, "fp", nil) {
				t.Fatal("readinessReplySucceeded with model should fail closed when models collaborator is nil")
			}
			c.recordTestPassed(ctx, "mac", "claude", proto.LauncherCheck{OK: true}, models.LauncherHealth{State: models.HealthNotLoggedIn})
			c.recordHealth(ctx, "mac", "claude", models.HealthResult{Err: "boom"})
			c.InvalidateMachine(ctx, "mac")
			c.RememberMainSuccess(ctx, "mac", proto.Session{SessionID: "m1"})

			// End-to-end Assess and toolSearchWords succeed safely with no collaborators wired.
			r := c.Assess(ctx, false, 0)
			if len(r.Steps) == 0 {
				t.Fatal("Assess returned no steps")
			}
			st := c.toolSearchWords(i18n.En, assistantwire.Device{ID: "mac", Name: "mac"},
				c.readinessStep(i18n.En, StepModel, StepProblem, proto.TurnErrorToolSearchUnsupported, "mac", "gw", "test_assistant"))
			if strings.Contains(st.Detail, "every tool") {
				t.Fatalf("unwired NodeAnnouncer claimed fallback support: %q", st.Detail)
			}
		})
	}

	t.Run("dynamic_history_timeout_updates_live", func(t *testing.T) {
		base := platformtest.NewBase(t)
		timeout := 250 * time.Millisecond
		c := New(fakeHost{base}, WithCollaborators(
			nil,
			func() time.Duration { return timeout },
			nil,
		))
		if got := c.historyTimeout(); got != 250*time.Millisecond {
			t.Fatalf("initial historyTimeout() = %v, want 250ms", got)
		}
		timeout = 42 * time.Millisecond
		if got := c.historyTimeout(); got != 42*time.Millisecond {
			t.Fatalf("shortened historyTimeout() = %v, want 42ms", got)
		}
		timeout = 0
		if got := c.historyTimeout(); got != defaultHistoryTimeout {
			t.Fatalf("zero historyTimeout() = %v, want %v", got, defaultHistoryTimeout)
		}
	})

	t.Run("wired_node_announcer_and_models_pure_helpers", func(t *testing.T) {
		base := platformtest.NewBase(t)
		announced := false
		c := New(fakeHost{base}, WithCollaborators(
			nil,
			nil,
			func() NodeAnnouncer { return toolSearchAnnouncer{announced: announced} },
		))
		if c.nodeAnnounced("mac", nodeproto.AssistantToolSearchFallback) {
			t.Fatal("expected false before announcement")
		}
		announced = true
		if !c.nodeAnnounced("mac", nodeproto.AssistantToolSearchFallback) {
			t.Fatal("expected true after announcement")
		}
		if c.nodeAnnounced("mac", "other_capability") {
			t.Fatal("expected false for unannounced capability")
		}
	})
}
