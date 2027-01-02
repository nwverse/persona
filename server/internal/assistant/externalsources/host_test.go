package externalsources

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeDirections struct {
	directions map[string]string
	unloaded   bool
}

func (f *fakeDirections) Snapshot(_ context.Context, id string) (direction.Direction, bool, bool) {
	if f.unloaded {
		return direction.Direction{}, false, false
	}
	name, ok := f.directions[id]
	return direction.Direction{Name: name}, ok, true
}

type fakePageRoutine struct{ isRoutine bool }

func (f fakePageRoutine) IsConversation(context.Context, string, string) bool { return f.isRoutine }

type fakePreparedWaiter struct {
	wait func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error)
}

func (f fakePreparedWaiter) Wait(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	if f.wait != nil {
		return f.wait(ctx, ix, op)
	}
	return approval.Outcome{}, nil
}

type fakeOwnerTurns struct {
	fn func(context.Context, string, string) ([]string, bool)
}

func (f fakeOwnerTurns) VerifiedOwnerTurnTexts(ctx context.Context, machine, session string) ([]string, bool) {
	if f.fn == nil {
		return nil, false
	}
	return f.fn(ctx, machine, session)
}

func emptyGuestPort(t *testing.T) *meetingbook.Port {
	t.Helper()
	st := &platformtest.MemStore{}
	svc := meetingbook.New(meetingbook.NewDeps(st, time.Now, func(m string) string { return m }, func(a, b string) bool { return a == b }, func(error) {}))
	p := meetingbook.NewPort(func() *meetingsessionapp.Service { return svc }, nil)
	return &p
}

// fakeHost is the component's Host in its tests: the platform's fake, with no main conversation, no to-dos and no
// tracks behind it, unless a test sets the field that says otherwise.
type fakeHost struct {
	*platformtest.FakeBase
	main       [2]string // the main conversation's machine and session
	directions map[string]string
	unloaded   bool // the direction book cannot be read
	leaders    []string
}

func (*fakeHost) AuditFleetAutonomy(context.Context, string, string, string, string, string, string, json.RawMessage, json.RawMessage, string, json.RawMessage, proto.DecisionClass, func(context.Context) error) error {
	return nil
}

func (*fakeHost) DispatchScheduleGuard(context.Context, string, string) error { return nil }

func (*fakeHost) EnsureTodosLoaded(context.Context) error { return nil }

func (*fakeHost) InternalFleetAutonomyCallerOK(context.Context, string, string) bool { return false }

func (*fakeHost) KnownSpace(context.Context, string) (string, error) { return "", nil }

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) testOptions(t *testing.T) []Option {
	t.Helper()
	guests := emptyGuestPort(t)
	return []Option{
		WithCardWait(func() time.Duration { return time.Minute }),
		WithDirections(func() DirectionSnapshotter {
			return &fakeDirections{directions: h.directions, unloaded: h.unloaded}
		}),
		WithGuests(func() *meetingbook.Port { return guests }),
		WithPageRoutine(func() PageRoutineChecker { return fakePageRoutine{} }),
		WithPreparedCard(func() PreparedCardWaiter { return fakePreparedWaiter{} }),
		WithMainOn(func(_ context.Context, machine, session string) bool {
			return h.main == [2]string{machine, session}
		}),
		WithSavedLeaders(func(context.Context) ([]string, bool) { return h.leaders, true }),
	}
}

// The component is made from a Host alone: it keeps the Host it was given, names its two route modules as the root
// registered them, and offers the external source tools to the main conversation on its machine alone.
func TestNewTakesNoService(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), main: [2]string{"server", "main"}}
	c := New(h, h.testOptions(t)...)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if got, want := c.SourceRoutes().Name(), seam.NewModuleName("external-sources"); got != want {
		t.Fatalf("source routes module %v, want %v", got, want)
	}
	if got, want := c.WatchRoutes().Name(), seam.NewModuleName("external-watches"); got != want {
		t.Fatalf("watch routes module %v, want %v", got, want)
	}
	var offered []string
	for _, tc := range []struct {
		machine, session string
		want             bool
	}{{"server", "main", true}, {"server", "side", false}, {"other", "main", false}, {"", "main", false}, {"server", "", false}} {
		if got := c.ToolCaller(t.Context(), tc.machine, tc.session); got != tc.want {
			t.Errorf("ToolCaller(%q, %q) = %v, want %v", tc.machine, tc.session, got, tc.want)
		}
		tools := c.SourceTools(t.Context(), tc.machine, tc.session)
		if got := len(tools) == 2; got != tc.want {
			t.Errorf("SourceTools(%q, %q) offered: %v, want %v", tc.machine, tc.session, got, tc.want)
		}
		for _, tool := range tools {
			offered = append(offered, tool.Name)
		}
	}
	if !slices.Equal(offered, []string{ReadTool, WriteTool}) {
		t.Fatalf("tools offered: %v", offered)
	}
	if !IsSourceTool(ReadTool) || !IsSourceTool(WriteTool) || IsSourceTool(WatchTool) || !IsWatchTool(WatchTool) || IsWatchTool(ReadTool) {
		t.Fatal("the tool predicates do not match the tools' names")
	}
	// The platform's MemStore keeps no watch rules, so no conversation gets watch_source.
	if tools := c.WatchTools(t.Context(), "server", "main"); tools != nil {
		t.Fatalf("watch tools without a watch store: %v", tools)
	}
}

// A binding's direction exists when the direction book has it, or when the saved settings already name it a leader;
// an unreadable book is an error, not a missing direction.
func TestDirectionExistsReadsTheBookThenTheLeaders(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), directions: map[string]string{"dir_a": "Release"}, leaders: []string{"dir_b"}}
	c := New(h, h.testOptions(t)...)
	for id, want := range map[assistantwire.ExternalTargetID]bool{"dir_a": true, "dir_b": true, "dir_c": false} {
		if got, err := c.DirectionExists(t.Context(), id); err != nil || got != want {
			t.Errorf("DirectionExists(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
	h.unloaded = true
	if _, err := c.DirectionExists(t.Context(), "dir_a"); err == nil {
		t.Fatal("an unreadable direction book reads as a direction that exists or not")
	}
}

// Missing collaborators fail closed on every security and authority boundary.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	store := newWatchFakeStore()
	base := platformtest.NewBase(t)
	base.SetStore(store)
	h := &fakeHost{FakeBase: base, main: [2]string{"server", "main"}, leaders: []string{"dir_a"}}
	c := New(h) // zero collaborators wired
	ctx := t.Context()

	if _, err := c.DirectionExists(ctx, "dir_a"); err == nil {
		t.Fatal("nil directions collaborator must fail closed with an error")
	}
	if c.watchOwnerConsentVerified(ctx, "server", "main", true, false, "", "Rule") {
		t.Fatal("nil owner-turns collaborator must fail closed")
	}
	if tools := c.WatchTools(ctx, "server", "main"); tools != nil {
		t.Fatalf("nil guest/page-routine collaborators must deny WatchTools, got %+v", tools)
	}
	res := c.RunWatchTool(ctx, assistantwire.ToolCall{Name: WatchTool, MachineID: "server", SessionID: "main"}, json.RawMessage(`{"action":"list"}`))
	if !res.IsError {
		t.Fatalf("nil guest/page-routine collaborators must deny RunWatchTool, got %+v", res)
	}
	// With only guests wired and page-routine still nil, watch access stays denied.
	guests := emptyGuestPort(t)
	cNoPR := New(h, WithGuests(func() *meetingbook.Port { return guests }))
	if tools := cNoPR.WatchTools(ctx, "server", "main"); tools != nil {
		t.Fatalf("nil page-routine collaborator must deny WatchTools, got %+v", tools)
	}
	// With only page-routine wired and guests still nil, watch access stays denied.
	cNoGuest := New(h, WithPageRoutine(func() PageRoutineChecker { return fakePageRoutine{} }))
	if tools := cNoGuest.WatchTools(ctx, "server", "main"); tools != nil {
		t.Fatalf("nil guests collaborator must deny WatchTools, got %+v", tools)
	}
	// Nil prepared card waiter fails closed with approval.ErrNotApplied.
	if _, err := c.waitPreparedCard(ctx, proto.Interaction{}, approval.Operation{}); !errors.Is(err, approval.ErrNotApplied) {
		t.Fatalf("nil prepared-card collaborator err = %v, want approval.ErrNotApplied", err)
	}
	// Nil watches-changed notifier is a safe no-op; wired notifier is invoked.
	c.watchesChanged(ctx)
	notified := 0
	New(h, WithWatchesChanged(func(context.Context) { notified++ })).watchesChanged(ctx)
	if notified != 1 {
		t.Fatalf("watchesChanged invoked %d times, want 1", notified)
	}
	// Nil todos-changed notifier is a safe no-op; wired notifier is invoked.
	c.todosChanged(ctx)
	todosNotified := 0
	New(h, WithTodosChanged(func(context.Context) { todosNotified++ })).todosChanged(ctx)
	if todosNotified != 1 {
		t.Fatalf("todosChanged invoked %d times, want 1", todosNotified)
	}
	// Nil MainOn fails closed (no write/read tool access).
	if c.ToolCaller(ctx, "server", "main") || c.ReadToolCaller(ctx, "server", "main") {
		t.Fatal("nil mainOn collaborator must fail closed")
	}
	if tools := c.SourceTools(ctx, "server", "main"); len(tools) != 0 {
		t.Fatalf("nil mainOn collaborator must deny SourceTools, got %+v", tools)
	}
	// Nil SavedLeaders fails closed with an error when the direction book does not already contain the id.
	cNoLeaders := New(h, WithDirections(func() DirectionSnapshotter {
		return &fakeDirections{directions: map[string]string{"dir_known": "Known"}}
	}))
	if exists, err := cNoLeaders.DirectionExists(ctx, "dir_known"); err != nil || !exists {
		t.Fatalf("DirectionExists(dir_known) = %v, %v; want true, nil", exists, err)
	}
	if _, err := cNoLeaders.DirectionExists(ctx, "dir_a"); err == nil {
		t.Fatal("nil savedLeaders collaborator must fail closed with an error")
	}
	// Nil TodoBook or nil-returning getter fails closed ("", false) and refuses todo target checks.
	for _, tc := range []struct {
		name string
		comp *Component
	}{
		{"omitted", c},
		{"nil_fn", New(h, WithTodoBook(nil))},
		{"nil_book", New(h, WithTodoBook(func() *todobook.Book { return nil }))},
	} {
		if title, ok := tc.comp.todoTitle("todo_1"); ok || title != "" {
			t.Fatalf("%s todoTitle = (%q, %v), want (\"\", false)", tc.name, title, ok)
		}
		if err := tc.comp.checkExternalTarget(ctx, assistantwire.ExternalTargetTodo, "todo_1"); !errors.Is(err, db.ErrTodoNotFound) {
			t.Fatalf("%s checkExternalTarget(todo) err = %v, want db.ErrTodoNotFound", tc.name, err)
		}
	}
	// Nil TrackTitle fails closed ("", false) and falls back to humanizing the slug in watch views.
	if title, ok := c.trackTitle(ctx, "release_ops"); ok || title != "" {
		t.Fatalf("nil trackTitle = (%q, %v), want (\"\", false)", title, ok)
	}
	if label := c.externalWatchSpaceLabel(ctx, i18n.Lang("en"), "release_ops"); label != "Release ops" {
		t.Fatalf("nil trackTitle space label = %q, want %q", label, "Release ops")
	}
}

func TestDirectCollaboratorWiring(t *testing.T) {
	ctx := t.Context()
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	book := todobook.New(todobook.NewConfig())
	if _, err := book.LoadInventory(ctx, todobook.NewInventoryDeps()); err != nil {
		t.Fatal(err)
	}
	book.AddRow(ctx, db.TodoRow{ID: "todo_42", Title: "Ship release"})

	c := New(h,
		WithTodoBook(func() *todobook.Book { return book }),
		WithTrackTitle(func(_ context.Context, slug string) (string, bool) {
			if slug == "ops" {
				return "Operations", true
			}
			return "", false
		}),
		WithMainOn(func(_ context.Context, machine, session string) bool {
			return machine == "box" && session == "main"
		}),
		WithSavedLeaders(func(context.Context) ([]string, bool) {
			return []string{"dir_saved"}, true
		}),
		WithDirections(func() DirectionSnapshotter {
			return &fakeDirections{directions: map[string]string{"dir_book": "Book"}}
		}),
	)

	if err := c.checkExternalTarget(ctx, assistantwire.ExternalTargetTodo, "todo_42"); err != nil {
		t.Fatalf("checkExternalTarget(existing todo) = %v, want nil", err)
	}
	if err := c.checkExternalTarget(ctx, assistantwire.ExternalTargetTodo, "todo_missing"); !errors.Is(err, db.ErrTodoNotFound) {
		t.Fatalf("checkExternalTarget(missing todo) = %v, want db.ErrTodoNotFound", err)
	}
	label := c.externalBindingLabel(ctx, assistantwire.ExternalBindingInput{
		ExternalRef: assistantwire.ExternalRef{Provider: "lark"},
		TargetKind:  assistantwire.ExternalTargetTodo,
		TargetID:    "todo_42",
	})
	if !strings.Contains(label, "Ship release") {
		t.Fatalf("externalBindingLabel = %q, want to contain %q", label, "Ship release")
	}
	if got := c.externalWatchSpaceLabel(ctx, i18n.Lang("en"), "ops"); got != "Operations" {
		t.Fatalf("externalWatchSpaceLabel(ops) = %q, want Operations", got)
	}
	if !c.ToolCaller(ctx, "box", "main") || c.ToolCaller(ctx, "box", "other") {
		t.Fatal("WithMainOn did not govern ToolCaller")
	}
	if ok, err := c.DirectionExists(ctx, "dir_saved"); err != nil || !ok {
		t.Fatalf("DirectionExists(dir_saved) = %v, %v; want true, nil", ok, err)
	}
}

// The summary route's paging: no limit and no offset is the whole summary; a limit of 0, above 100, negative, repeated
// or not a number is refused, as is an offset past a million.
func TestExternalSummaryWindow(t *testing.T) {
	for _, tc := range []struct {
		query  string
		window *assistantwire.ExternalSummaryWindow
		valid  bool
	}{
		{"", nil, true},
		{"limit=10", &assistantwire.ExternalSummaryWindow{Limit: 10}, true},
		{"offset=20", &assistantwire.ExternalSummaryWindow{Limit: externalSummaryDefaultLimit, Offset: 20}, true},
		{"limit=100&offset=1000000", &assistantwire.ExternalSummaryWindow{Limit: 100, Offset: 1_000_000}, true},
		{"limit=0", nil, false},
		{"limit=101", nil, false},
		{"limit=-1", nil, false},
		{"limit=1&limit=2", nil, false},
		{"limit=ten", nil, false},
		{"offset=1000001", nil, false},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		window, valid := externalSummaryWindow(q)
		if valid != tc.valid || (window == nil) != (tc.window == nil) || (window != nil && *window != *tc.window) {
			t.Errorf("%q: %+v, %v; want %+v, %v", tc.query, window, valid, tc.window, tc.valid)
		}
	}
}

// A watch's plain view hides opaque ids (chat, user and message ids, UUIDs, long digit runs and tokens) and keeps what
// a person reads: a name, an address, a domain.
func TestWatchViewHidesOpaqueIDs(t *testing.T) {
	for raw, opaque := range map[string]bool{
		"oc_8f2a91": true, "OU_abc": true, "123456": true, "12345": false,
		"3f2504e0-4f89-11d3-9a0c-0305e82c3301": true, "a1b2c3d4e5f6g7h8": true,
		"Release team": false, "me@example.com": false, "example.com": false, "": true,
	} {
		if got := isOpaqueWatchID(raw); got != opaque {
			t.Errorf("isOpaqueWatchID(%q) = %v, want %v", raw, got, opaque)
		}
	}
	if got := formatWatchMentions(i18n.Lang("en"), []string{" alice ", "@bob", "ou_123", ""}); !slices.Equal(got, []string{"@alice", "@bob"}) {
		t.Fatalf("mentions %v", got)
	}
	if got := humanizeWatchSlug("health_and-fitness"); got != "Health and fitness" {
		t.Fatalf("slug %q", got)
	}
}

func TestWatchViewNamesDirectMessagesInPlainWords(t *testing.T) {
	en := i18n.Lang("en")
	label := i18n.T(en, "assistant-external_watches.mention_direct_messages")
	got := formatWatchMentions(en, []string{"me", "dm", "@DM", " Dm ", "@alice"})
	if want := []string{"@me", label, label, label, "@alice"}; !slices.Equal(got, want) {
		t.Fatalf("mentions %q, want %q", got, want)
	}
	if label != "direct messages" {
		t.Fatalf("English label %q", label)
	}
	if summary := externalWatchMatchSummary(en, "Lark chat", nil, nil, nil, nil, formatWatchMentions(en, []string{"me", "dm"})); summary != "Lark chat · Mentions @me, direct messages" {
		t.Fatalf("match summary %q", summary)
	}
	for _, l := range []i18n.Lang{"zh-Hans", "ja"} {
		if got := formatWatchMentions(l, []string{"dm"}); len(got) != 1 || got[0] == "" || strings.Contains(got[0], "@") || got[0] == label {
			t.Errorf("%s: dm shown as %q", l, got)
		}
	}
}

func TestDirectionLeaderReadOnlyExternalSourcesAccess(t *testing.T) {
	h := &fakeHost{
		FakeBase:   platformtest.NewBase(t),
		main:       [2]string{"server", "main"},
		directions: map[string]string{"dir_alpha": "Alpha Direction"},
	}
	c := New(h, h.testOptions(t)...).WithLeaderCaller(func(_ context.Context, machine, session string) bool {
		return machine == "server" && session == "dir_alpha"
	})
	ctx := t.Context()

	// Main gets both read and write; Direction Leader gets read only; ordinary session gets neither.
	if !c.ToolCaller(ctx, "server", "main") || !c.ReadToolCaller(ctx, "server", "main") {
		t.Fatal("main must have both write and read caller access")
	}
	if c.ToolCaller(ctx, "server", "dir_alpha") {
		t.Fatal("direction leader must NOT satisfy write ToolCaller")
	}
	if !c.ReadToolCaller(ctx, "server", "dir_alpha") {
		t.Fatal("direction leader must satisfy ReadToolCaller")
	}
	if c.ToolCaller(ctx, "server", "side") || c.ReadToolCaller(ctx, "server", "side") {
		t.Fatal("ordinary session must be denied both read and write")
	}

	mainTools := c.SourceTools(ctx, "server", "main")
	if len(mainTools) != 2 || mainTools[0].Name != ReadTool || mainTools[1].Name != WriteTool {
		t.Fatalf("main SourceTools = %+v, want [read, write]", mainTools)
	}
	leaderTools := c.SourceTools(ctx, "server", "dir_alpha")
	if len(leaderTools) != 1 || leaderTools[0].Name != ReadTool {
		t.Fatalf("leader SourceTools = %+v, want [read] only", leaderTools)
	}
	if sideTools := c.SourceTools(ctx, "server", "side"); len(sideTools) != 0 {
		t.Fatalf("side SourceTools = %+v, want empty", sideTools)
	}

	// Write tool execution is strictly denied for Direction Leader.
	writeRes := c.RunSourceTool(ctx, assistantwire.ToolCall{MachineID: "server", SessionID: "dir_alpha", Name: WriteTool}, json.RawMessage(`{"action":"set_policy","external_ref":{"provider":"lark"},"policy":{"mode":"realtime"}}`))
	if !writeRes.IsError {
		t.Fatalf("direction leader write call must fail closed: %+v", writeRes)
	}
	// Read tool execution is denied for an ordinary non-leader session.
	sideRead := c.RunSourceTool(ctx, assistantwire.ToolCall{MachineID: "server", SessionID: "side", Name: ReadTool}, json.RawMessage(`{"action":"list"}`))
	if !sideRead.IsError {
		t.Fatalf("ordinary session read call must fail closed: %+v", sideRead)
	}
}
