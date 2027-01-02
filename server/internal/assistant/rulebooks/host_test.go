package rulebooks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, the settings a test gives it, and no node or
// leader behind it.
type fakeHost struct {
	*platformtest.FakeBase
	installed  bool
	rulebooks  []assistantwire.RulebookConfig
	factbooks  []assistantwire.FactbookConfig
	ownMachine string
	main       string
}

func (fakeHost) NodeCall(context.Context, string, string, any, any) error {
	return assistantwire.ErrNoDevice
}

func (h fakeHost) Settings(context.Context) SettingsSnapshot {
	return NewSettingsSnapshot(h.rulebooks, h.factbooks, h.ownMachine, h.main)
}

func (fakeHost) SaveRulebooks(context.Context, []assistantwire.RulebookConfig) error { return nil }

func (fakeHost) SaveFactbooks(context.Context, []assistantwire.FactbookConfig) error { return nil }

func (fakeHost) IsLeader(context.Context, string) bool { return false }

func withTestInstalled(fn func() bool) Option {
	return func(c *Component) { c.host.storeInstalledFn = fn }
}

func withTestRunning() Option {
	var ptr atomic.Pointer[context.Context]
	ctx := context.Background()
	ptr.Store(&ctx)
	return func(c *Component) { c.host.running = &ptr }
}

func withTestOwnerReader(fn func(ctx context.Context, machine, session string) bool) Option {
	return func(c *Component) { c.host.ownerReaderHook = fn }
}

func withTestDirectionProject(fn func(ctx context.Context, id string) (string, bool)) Option {
	return func(c *Component) { c.host.directionHook = fn }
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"). It reads the
// rulebooks the owner set up only once a store is installed, and only the valid ones, in the order saved.
func TestNewTakesNoService(t *testing.T) {
	ctx := context.Background()
	h := fakeHost{FakeBase: platformtest.NewBase(t), rulebooks: []assistantwire.RulebookConfig{
		exampleRulebook(), {Slug: "../not-a-slug", Title: "x"}, {Slug: "second-book", Title: "Second"}}}
	c := New(h, withTestInstalled(func() bool { return h.installed }))
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if got := c.LoadRulebooks(ctx); got == nil || len(got) != 0 {
		t.Fatalf("rulebooks without a store: %+v", got)
	}
	h.installed = true
	var slugs []string
	for _, b := range c.LoadRulebooks(ctx) {
		slugs = append(slugs, b.Slug)
	}
	if !slices.Equal(slugs, []string{"example-book", "second-book"}) {
		t.Fatalf("rulebooks %v", slugs)
	}
}

type failClosedLeaderHost struct{ fakeHost }

func (failClosedLeaderHost) IsLeader(context.Context, string) bool { return true }

// TestNilCollaboratorsFailClosed locks in fail-closed behavior whenever construction-time collaborators are omitted or
// return nil: no store installed, not running, never an owner reader, no open direction, no extension ledger read access,
// and no panic on entry change notifications.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	book := exampleRulebook()
	book.Audience.Roles = []string{"main", "leader", "leader:alpha"}
	book.Audience.Project = "alpha"
	book.Audience.InjectSnapshot = true
	book.Writers.Roles = []string{"leader:alpha"}

	base := platformtest.NewBase(t)
	h := failClosedLeaderHost{fakeHost{
		FakeBase:   base,
		rulebooks:  []assistantwire.RulebookConfig{book},
		factbooks:  []assistantwire.FactbookConfig{{Slug: "facts", Title: "Facts"}},
		ownMachine: "own-box",
		main:       "main-1",
	}}

	cases := []struct {
		name string
		opts []Option
	}{
		{name: "omitted options"},
		{
			name: "nil-returning option callbacks",
			opts: []Option{
				WithCollaborators(
					nil,
					nil,
					func() *meetingbook.Port { return nil },
					func() *direction.Owner { return nil },
					func() *entries.Component { return nil },
					func() EntriesEventPublisher { return nil },
				),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(h, tc.opts...)

			if c.isRunning() {
				t.Fatal("isRunning() = true with nil running collaborator, want false")
			}
			if c.storeInstalled() {
				t.Fatal("storeInstalled() = true with nil storeInstalled collaborator, want false")
			}
			if got := c.LoadRulebooks(ctx); len(got) != 0 {
				t.Fatalf("LoadRulebooks() with nil storeInstalled = %+v, want empty", got)
			}
			if got := c.loadFactbooks(ctx); len(got) != 0 {
				t.Fatalf("loadFactbooks() with nil storeInstalled = %+v, want empty", got)
			}
			if c.ownerReader(ctx, "own-box", "main-1") {
				t.Fatal("ownerReader() = true with nil guest book, want false")
			}
			if _, err := c.ToolRead(ctx, "own-box", "main-1", json.RawMessage(`{}`), time.Now()); err == nil || !strings.Contains(err.Error(), "only available in the owner's assistant conversations") {
				t.Fatalf("ToolRead() with nil guest book = err %v, want owner refusal", err)
			}
			if proj, open := c.directionProject(ctx, "lead-1"); proj != "" || open {
				t.Fatalf("directionProject() = (%q, %v) with nil directions, want (\"\", false)", proj, open)
			}
			if roles := c.CallerRoles(ctx, "lead-1"); len(roles) != 0 {
				t.Fatalf("CallerRoles(lead-1) with nil directions = %v, want empty (fail closed)", roles)
			}
			if c.rulebookWriterRole(ctx, book, "lead-1") {
				t.Fatal("rulebookWriterRole(leader:alpha) = true with nil directions, want false")
			}
			if allowed, personal := c.entriesReadAccess("ext-1"); allowed || personal {
				t.Fatalf("entriesReadAccess() = (%v, %v) with nil entries, want (false, false)", allowed, personal)
			}
			extCtx := assistantwire.WithEntriesReader(ctx, "ext-1")
			if _, handled, err := c.Request(extCtx, assistantwire.MethodAssistantRulebooksList, json.RawMessage(`{}`)); !handled || err == nil {
				t.Fatalf("Request(rulebooks.list) with nil entries = handled=%v err=%v, want permission_denied", handled, err)
			}
			if err := c.emitEntriesChanged(assistantwire.AssistantEntriesChanged{ID: "e-1", RecordID: "e-1", Status: "active", Rulebook: book.Slug}); err != nil {
				t.Fatalf("emitEntriesChanged() with nil publisher = %v, want nil", err)
			}
			// View debounce with nil running must not schedule timers.
			c.rulebookViewChanged(book.Slug)
			c.views.mu.Lock()
			timers := len(c.views.timers)
			c.views.mu.Unlock()
			if timers != 0 {
				t.Fatalf("rulebookViewChanged scheduled %d timer(s) while not running, want 0", timers)
			}
			// Advisor audit summary with nil storeInstalled returns nil without reading store.
			c.advisor = &advisor{}
			if got := c.AuditSummary(ctx, time.Now().Add(-time.Hour), time.Now()); got != nil {
				t.Fatalf("AuditSummary() with nil storeInstalled = %+v, want nil", got)
			}
			// LeaderSection with nil directions must not treat any project-scoped book as matching.
			if got := c.LeaderSection(ctx, "own-box", "lead-1", nil, func(context.Context, string, string) bool { return true }, strings.ToLower); got != "" {
				t.Fatalf("LeaderSection() with nil storeInstalled/directions = %q, want empty", got)
			}
			// Ensure Entries() fails cleanly when store has no ledger.
			if _, err := c.Entries(ctx, book.Slug, false); err == nil {
				t.Fatal("Entries() without ledger store = nil error, want error")
			}
			_ = proto.AssistantEntry{}
		})
	}
}

type countingSettingsHost struct {
	fakeHost
	reads atomic.Int32
}

func (h *countingSettingsHost) Settings(ctx context.Context) SettingsSnapshot {
	h.reads.Add(1)
	return h.fakeHost.Settings(ctx)
}

type stubEntriesPublisher struct {
	events []assistantwire.AssistantEntriesChanged
}

func (p *stubEntriesPublisher) EntriesEvent(event string, params any) error {
	if event == assistantwire.EventAssistantEntriesChanged {
		if ev, ok := params.(assistantwire.AssistantEntriesChanged); ok {
			p.events = append(p.events, ev)
		}
	}
	return nil
}

// TestWiredCollaboratorsAndSingleSettingsRead verifies that consolidated Settings(ctx) reads happen once per operation
// (no read amplification) and that real construction-time collaborators work through WithCollaborators.
func TestWiredCollaboratorsAndSingleSettingsRead(t *testing.T) {
	ctx := context.Background()
	book := exampleRulebook()
	book.Audience.Roles = []string{"main"}
	book.Audience.InjectSnapshot = true
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: "en"})
	rule := exampleRule("r-1", "style", "concise", 10, "Keep replies short.")
	base.SetStore(leaderStore{
		MemStore: base.MemStore(),
		kept:     &leaderKept{},
		rules:    map[string][]proto.AssistantEntry{book.Slug: {rule}},
	})

	var running atomic.Pointer[context.Context]
	runCtx := context.Background()
	running.Store(&runCtx)
	pub := &stubEntriesPublisher{}

	h := &countingSettingsHost{
		fakeHost: fakeHost{
			FakeBase:   base,
			installed:  true,
			rulebooks:  []assistantwire.RulebookConfig{book},
			factbooks:  []assistantwire.FactbookConfig{{Slug: "facts", Title: "Facts"}},
			ownMachine: "own-box",
			main:       "main-1",
		},
	}
	c := New(h,
		WithCollaborators(
			&running,
			func() bool { return h.installed },
			nil,
			func() *direction.Owner { return direction.New(base, time.Now, time.AfterFunc) },
			nil,
			func() EntriesEventPublisher { return pub },
		),
		withTestOwnerReader(func(context.Context, string, string) bool { return true }),
	)

	if !c.isRunning() {
		t.Fatal("isRunning() = false with live running context, want true")
	}
	if !c.storeInstalled() {
		t.Fatal("storeInstalled() = false with installed store, want true")
	}
	if err := c.emitEntriesChanged(assistantwire.AssistantEntriesChanged{ID: "e-1", RecordID: "e-1", Status: "active", Rulebook: book.Slug}); err != nil {
		t.Fatalf("emitEntriesChanged: %v", err)
	}
	if len(pub.events) != 1 || pub.events[0].ID != "e-1" {
		t.Fatalf("published events = %+v, want 1 event for e-1", pub.events)
	}

	// RulebooksList reads rulebooks and factbooks from a single Settings(ctx) call.
	h.reads.Store(0)
	res, handled, err := c.Request(ctx, assistantwire.MethodAssistantRulebooksList, json.RawMessage(`{}`))
	if !handled || err != nil {
		t.Fatalf("Request(rulebooks.list): handled=%v err=%v", handled, err)
	}
	list := res.(assistantwire.RulebooksListResult)
	if len(list.Rulebooks) != 1 || len(list.Factbooks) != 1 {
		t.Fatalf("RulebooksListResult = %+v, want 1 rulebook and 1 factbook", list)
	}
	if got := h.reads.Load(); got != 1 {
		t.Fatalf("rulebooks.list Settings() calls = %d, want 1", got)
	}

	// ToolRead reads ownMachine and rulebooks from a single Settings(ctx) call.
	h.reads.Store(0)
	out, err := c.ToolRead(ctx, "own-box", "main-1", json.RawMessage(`{}`), time.Now())
	if err != nil || !strings.Contains(out, "Keep replies short.") {
		t.Fatalf("ToolRead: out=%q err=%v", out, err)
	}
	if got := h.reads.Load(); got != 1 {
		t.Fatalf("ToolRead Settings() calls = %d, want 1", got)
	}

	// MainSection reads main conversation id and rulebooks from a single Settings(ctx) call.
	h.reads.Store(0)
	sec := c.MainSection(ctx, "own-box", "main-1", nil, func(context.Context, string, string) bool { return true }, strings.ToLower)
	if !strings.Contains(sec, "Keep replies short.") {
		t.Fatalf("MainSection missing rule: %q", sec)
	}
	if got := h.reads.Load(); got != 1 {
		t.Fatalf("MainSection Settings() calls = %d, want 1", got)
	}
}

func TestWriterDecisionReportsTheSameGrantItChecks(t *testing.T) {
	book := exampleRulebook()
	book.Writers.Roles = []string{"main", "leader"}
	h := fakeHost{FakeBase: platformtest.NewBase(t), main: "home", rulebooks: []assistantwire.RulebookConfig{book}}
	c := New(h, withTestInstalled(func() bool { return true }))
	for _, caller := range []string{"home", "worker"} {
		d := c.WriterDecision(t.Context(), book.Slug, caller)
		if d.Allowed != (caller == "home") || !slices.Equal(d.AllowedRoles, book.Writers.Roles) {
			t.Errorf("writer %s: %+v", caller, d)
		}
	}
}
