package availability

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type minimalHost struct {
	Host
	store  platform.Store
	role   supervisionrole.Role
	events []recordedEvent
	routes map[string]http.HandlerFunc
}

func (h *minimalHost) Store() platform.Store                   { return h.store }
func (h *minimalHost) Location(context.Context) *time.Location { return time.UTC }
func (h *minimalHost) Handle(pattern string, fn http.HandlerFunc) {
	if h.routes == nil {
		h.routes = map[string]http.HandlerFunc{}
	}
	h.routes[pattern] = fn
}
func (h *minimalHost) NodeSession(string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (h *minimalHost) AssistantConversation(string, string) bool          { return true }
func (h *minimalHost) ConversationMachine(context.Context, string) string { return "mac" }
func (h *minimalHost) ConversationRole(context.Context, string) supervisionrole.Role {
	return h.role
}
func (h *minimalHost) OpenTasks() int                                             { return 0 }
func (h *minimalHost) QueuedConversations(context.Context, time.Time) []QueuedNow { return nil }
func (h *minimalHost) TaskAsks(context.Context, time.Time) []TaskAsk              { return nil }
func (h *minimalHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.events = append(h.events, recordedEvent{machine, session, kind, detail})
}

type workEventsStore struct {
	platform.Store
	events []db.WorkEvent
	err    error
}

func (s workEventsStore) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	return s.events, s.err
}

func TestNilCollaboratorsAreSafe(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	// Nil RoundBook receiver is safe for every method.
	var nilRounds *RoundBook
	if src, started, ok := nilRounds.Open("m", "s"); ok || src != "" || !started.IsZero() {
		t.Fatalf("nil RoundBook.Open = (%q, %v, %v), want zero/false", src, started, ok)
	}
	nilRounds.Start("m", "s", RoundOwner, now)
	if nilRounds.Rename("m", "s", RoundOther, RoundOwner) {
		t.Fatal("nil RoundBook.Rename = true, want false")
	}
	if src, started, ok := nilRounds.Close("m", "s"); ok || src != "" || !started.IsZero() {
		t.Fatalf("nil RoundBook.Close = (%q, %v, %v), want zero/false", src, started, ok)
	}
	if src, started, ok := nilRounds.LastEnded("m", "s"); ok || src != "" || !started.IsZero() {
		t.Fatalf("nil RoundBook.LastEnded = (%q, %v, %v), want zero/false", src, started, ok)
	}
	nilRounds.RecordEnded("m", "s", RoundOwner, now)

	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{"no options", nil},
		{"nil option", []Option{nil}},
		{"nil collaborators", []Option{WithCollaborators(nil, nil)}},
		{"nil-returning models getter", []Option{WithCollaborators(nil, func() *models.Component { return nil })}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &minimalHost{role: supervisionrole.RoleMain()}
			c := New(h, tc.opts...)

			// Round lifecycle methods with nil RoundBook must not panic.
			c.AvailStartedBy("mac", "conv", RoundOwner, now)
			c.AvailOwnerSpoke(assistantwire.SessionRef{MachineID: "mac", SessionID: "conv"}, now)
			c.AvailTurnStarted("mac", "conv", true, now)
			c.AvailTurnEnded(ctx, "mac", "conv", now)
			c.AvailStopped("mac", "conv", now)

			// Models-dependent reads with nil models must fail closed.
			if model, effort := c.SupervisorRuns(ctx, "conv", SupervisorMain); model != "" || effort != "" {
				t.Fatalf("SupervisorRuns = (%q, %q), want empty", model, effort)
			}
			if model, name, lower, ok := c.SupervisorTier(ctx, true); ok || model != "" || name != "" || lower != "" {
				t.Fatalf("SupervisorTier = (%q, %q, %q, %v), want empty/false", model, name, lower, ok)
			}

			// Store-backed workEvents with nil store returns ok=false.
			if evs, ok, err := c.workEvents(ctx, now.Add(-time.Hour)); ok || err != nil || len(evs) != 0 {
				t.Fatalf("workEvents(nil store) = (%v, %v, %v), want (nil, false, nil)", evs, ok, err)
			}
		})
	}
}

func TestRoundBookLifecycleAndRename(t *testing.T) {
	var rb RoundBook
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rb.Start("mac", "c1", RoundOther, t0)
	if src, at, open := rb.Open("mac", "c1"); !open || src != RoundOther || !at.Equal(t0) {
		t.Fatalf("Open = (%q, %v, %v)", src, at, open)
	}
	if !rb.Rename("mac", "c1", RoundOther, RoundOwner) {
		t.Fatal("Rename on open round failed")
	}
	if rb.Rename("mac", "c1", RoundOther, proto.SourceSupervision) {
		t.Fatal("Rename matched mismatched source")
	}
	if src, at, ok := rb.Close("mac", "c1"); !ok || src != RoundOwner || !at.Equal(t0) {
		t.Fatalf("Close = (%q, %v, %v)", src, at, ok)
	}
	if _, _, open := rb.Open("mac", "c1"); open {
		t.Fatal("Open still true after Close")
	}
	if src, at, ok := rb.LastEnded("mac", "c1"); !ok || src != RoundOwner || !at.Equal(t0) {
		t.Fatalf("LastEnded = (%q, %v, %v)", src, at, ok)
	}

	// Rename falls back to ended round when none is open.
	rb.RecordEnded("mac", "c2", RoundOther, t0)
	if !rb.Rename("mac", "c2", RoundOther, proto.SourceSupervision) {
		t.Fatal("Rename on ended round failed")
	}
	if src, _, ok := rb.LastEnded("mac", "c2"); !ok || src != proto.SourceSupervision {
		t.Fatalf("LastEnded after rename = (%q, %v)", src, ok)
	}
}

func TestSupervisorRoleAndWorkEventsRoute(t *testing.T) {
	ctx := context.Background()
	var zeroRole supervisionrole.Role
	cases := []struct {
		role supervisionrole.Role
		want string
		main bool
	}{
		{supervisionrole.RoleMain(), SupervisorMain, true},
		{supervisionrole.RoleBackground(), SupervisorBackground, false},
		{supervisionrole.RoleLeader(), SupervisorLeader, false},
		{supervisionrole.RoleSide(), SupervisorOther, false},
		{zeroRole, SupervisorOther, false},
	}
	for _, tc := range cases {
		h := &minimalHost{role: tc.role}
		c := New(h)
		if got := c.supervisorRole(ctx, "conv"); got != tc.want {
			t.Fatalf("supervisorRole(%v) = %q, want %q", tc.role, got, tc.want)
		}
		if got := c.isMain(ctx, "conv"); got != tc.main {
			t.Fatalf("isMain(%v) = %v, want %v", tc.role, got, tc.main)
		}
	}
	if New(&minimalHost{role: supervisionrole.RoleMain()}).isMain(ctx, "") {
		t.Fatal("isMain empty id = true, want false")
	}

	// Route returns 503 without workEventsReader store, 503 on error, and 200 with events.
	hNoDB := &minimalHost{role: supervisionrole.RoleSide()}
	cNoDB := New(hNoDB)
	cNoDB.AvailabilityRoutes()
	rec := httptest.NewRecorder()
	hNoDB.routes["GET /api/v1/assistant/availability"](rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/availability", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-db status = %d, want 503", rec.Code)
	}

	hErr := &minimalHost{role: supervisionrole.RoleSide(), store: workEventsStore{err: errors.New("boom")}}
	cErr := New(hErr)
	cErr.AvailabilityRoutes()
	rec = httptest.NewRecorder()
	hErr.routes["GET /api/v1/assistant/availability"](rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/availability", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("store-err status = %d, want 503", rec.Code)
	}

	hOK := &minimalHost{role: supervisionrole.RoleSide(), store: workEventsStore{}}
	cOK := New(hOK)
	cOK.AvailabilityRoutes()
	rec = httptest.NewRecorder()
	hOK.routes["GET /api/v1/assistant/availability"](rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/availability?hours=24", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ok status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var stats AvailabilityStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil || stats.Hours != 24 {
		t.Fatalf("decoded stats = (%+v, %v), want hours=24", stats, err)
	}
}
