package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

type panicOnNilHost struct {
	*platformtest.FakeBase
}

func (p *panicOnNilHost) Lang(ctx context.Context) i18n.Lang {
	return p.FakeBase.Lang(ctx)
}

func (p *panicOnNilHost) Location(ctx context.Context) *time.Location {
	return p.FakeBase.Location(ctx)
}

type panicOnNilAuthority struct {
	facts CallerFacts
}

func (p *panicOnNilAuthority) RetireCallerFacts(context.Context) (CallerFacts, error) {
	return p.facts, nil
}

// TestNilCollaboratorsFailClosed verifies that nil/zero Components, nil/typed-nil Hosts, omitted Options,
// explicit nil Options, explicit nil callbacks, nil-returning knowledge getters, and typed-nil CallerAuthority
// never panic and fail closed across engine opening, outward reading, write checks, display formatters,
// Lang/Location fallbacks, and WithTodoStore.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	var typedNilHost *panicOnNilHost
	var typedNilAuthority *panicOnNilAuthority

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
			build: func(*testing.T) *Component { return New(typedNilHost) },
		},
		{
			name:  "typed_nil_host_with_todo_store",
			build: func(*testing.T) *Component { return New(typedNilHost, WithTodoStore(nil)) },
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
					WithKnowledge(nil),
					WithAccessPolicy(nil, nil),
					WithFormatting(nil, nil, nil),
					WithCallerAuthority(nil),
					WithTodoStore(nil),
				)
			},
		},
		{
			name: "nil_returning_knowledge_and_typed_nil_authority",
			build: func(t *testing.T) *Component {
				return New(platformtest.NewBase(t),
					WithKnowledge(func(context.Context) (*kb.Engine, error) { return nil, nil }),
					WithAccessPolicy(nil, nil),
					WithFormatting(nil, nil, nil),
					WithCallerAuthority(typedNilAuthority),
				)
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.build(t)

			// Knowledge must fail closed with non-nil error.
			if e, err := c.knowledge(ctx); err == nil || e != nil {
				t.Fatalf("knowledge() = (%v, %v), want (nil, error)", e, err)
			}
			// Tool must fail closed on knowledge unavailable across every tool kind.
			for _, name := range []string{"kb_search", "kb_list", "kb_get", "kb_update", "kb_relations", "memory_remember", "kb_graph"} {
				if _, err := c.Tool(ctx, name, json.RawMessage(`{}`)); err == nil {
					t.Fatalf("Tool(%s) succeeded without wired knowledge", name)
				}
			}

			// OutwardReader must fail closed to true (conservative outward view).
			if !c.outwardReader(ctx) {
				t.Fatal("outwardReader() = false, want true (fail-closed)")
			}
			// profileSkip must enforce private-profile filtering when outwardReader fails closed.
			if skips := c.profileSkip(ctx); len(skips) == 0 {
				t.Fatal("profileSkip() returned empty slice under fail-closed outwardReader")
			}

			// CheckWrite must fail closed with non-nil error.
			if err := c.checkWrite(ctx, json.RawMessage(`{"kind":"projects","id":"alpha","summary":"x"}`)); err == nil {
				t.Fatal("checkWrite() = nil, want non-nil error (fail-closed)")
			}

			// Display formatters must safely return "" with zero panics.
			if got := c.minutesActionLines(ctx, "rec-1", &kb.Minutes{Markdown: "m"}); got != "" {
				t.Fatalf("minutesActionLines() = %q, want empty", got)
			}
			if got := c.recapActionLines(ctx, "rec-1", &kb.DayRecap{Markdown: "r"}); got != "" {
				t.Fatalf("recapActionLines() = %q, want empty", got)
			}
			if got := c.listRank("P0", 90); got != "" {
				t.Fatalf("listRank() = %q, want empty", got)
			}

			// Lang and Location must never panic and fall back to i18n.Default / time.UTC when host is nil/typed-nil.
			if got := c.lang(ctx); got == "" {
				t.Fatal("lang() = empty, want non-empty default")
			}
			if got := c.location(ctx); got == nil {
				t.Fatal("location() = nil, want non-nil *time.Location")
			}

			// ResolveHandoffProject must preserve explicit project without panicking when knowledge is unavailable.
			if got, required := c.ResolveHandoffProject(ctx, " explicit-proj ", "server", "/code/x", nil); got != "explicit-proj" || required {
				t.Fatalf("ResolveHandoffProject() = (%q, %v), want (%q, false)", got, required, "explicit-proj")
			}

			// MainFacts and WorkerSearch must fail closed without panicking.
			if rows := c.MainFacts(WithMemoryPersonal(ctx, true), "warehouse"); len(rows) != 0 {
				t.Fatalf("MainFacts() returned %d rows, want 0", len(rows))
			}
			ws := c.WorkerSearch(func(context.Context) (string, string) { return "task-1", "alpha" }, t.Logf)
			if rows, status, _ := ws(ctx, "warehouse"); len(rows) != 0 || status != "" {
				t.Fatalf("WorkerSearch() = (%d, %q), want (0, %q)", len(rows), status, "")
			}

			// PrepareHandoff / HandoffFacts / PrepareTaskHandoff must fail closed without panicking.
			if rows, recheck := c.PrepareHandoff(ctx, "warehouse", "alpha", "en", func(context.Context) bool { return true }); len(rows) != 0 || recheck != nil {
				t.Fatalf("PrepareHandoff() = (%d, %t), want (0, false)", len(rows), recheck != nil)
			}
			if rows := c.HandoffFacts(ctx, "warehouse", "alpha", "en", func(context.Context) bool { return true }); len(rows) != 0 {
				t.Fatalf("HandoffFacts() = %d rows, want 0", len(rows))
			}
			if rows, recheck := c.PrepareTaskHandoff(ctx, BeginWorkerHandoff(), nil, "warehouse", "check", "alpha", "en", func(context.Context) bool { return true }); len(rows) != 0 || recheck != nil {
				t.Fatalf("PrepareTaskHandoff() = (%d, %t), want (0, false)", len(rows), recheck != nil)
			}

			// warnings must fail closed to empty slice without panicking.
			if w := c.warnings(ctx); len(w) != 0 {
				t.Fatalf("warnings() returned %d items, want 0", len(w))
			}
		})
	}
}

// TestNilAndTypedNilHostLangLocationDefaults verifies that nil Component, nil Host, and typed-nil Host
// explicitly resolve Lang to i18n.Default and Location to time.UTC (including through WithTodoStore).
func TestNilAndTypedNilHostLangLocationDefaults(t *testing.T) {
	ctx := t.Context()
	var typedNilHost *panicOnNilHost

	for _, tc := range []struct {
		name string
		c    *Component
	}{
		{"nil_component", nil},
		{"zero_component", &Component{}},
		{"nil_host", New(nil, WithTodoStore(nil))},
		{"typed_nil_host", New(typedNilHost, WithTodoStore(nil))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.c.lang(ctx); got != i18n.Default {
				t.Fatalf("lang() = %q, want %q", got, i18n.Default)
			}
			if got := tc.c.location(ctx); got != time.UTC {
				t.Fatalf("location() = %v, want %v", got, time.UTC)
			}
		})
	}
}

// TestUnwiredAccessPolicyFailClosedWithEngine verifies end-to-end tool behavior when WithKnowledge is wired
// but WithAccessPolicy / WithFormatting are omitted or passed nil callbacks:
//   - outwardReader fails closed (true): sensitive docs and private profile sections are hidden;
//   - checkWrite fails closed (non-nil error): kb_update, kb_relations, and memory_remember all refuse writes;
//   - formatting callbacks safely omit rank / action lines without panicking;
//   - typed-nil CallerAuthority fails closed with ErrRetireForbidden.
func TestUnwiredAccessPolicyFailClosedWithEngine(t *testing.T) {
	ctx := t.Context()
	h := newHost(t)

	if err := h.e.Store.PutItem(&kb.Item{
		Kind:      kb.KindDoc,
		ID:        "doc-secret",
		Title:     "Tax Filing",
		Sensitive: true,
		Category:  "finance",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutItem(&kb.Item{
		Kind:  kb.KindDoc,
		ID:    "doc-public",
		Title: "Public Handbook",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "alpha", kb.UserUpdate{Update: kb.Update{Summary: "Alpha"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.AppendProjectMemory("alpha", kb.ProjectMemoryRecord{
		ID: "rec-1", Type: kb.ProjectMemoryPitfall, Conclusion: "keep",
	}); err != nil {
		t.Fatal(err)
	}

	var typedNilAuthority *panicOnNilAuthority
	c := New(h, WithKnowledge(h.Knowledge), WithCallerAuthority(typedNilAuthority))

	// kb_get on sensitive doc must fail closed as not found (outwardReader=true).
	if _, err := c.Tool(ctx, "kb_get", json.RawMessage(`{"kind":"docs","id":"doc-secret"}`)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("kb_get sensitive doc err = %v, want kb.ErrNotFound", err)
	}
	// kb_list must hide sensitive doc and omit rank badge without panicking.
	listOut, err := c.Tool(ctx, "kb_list", json.RawMessage(`{"kind":"docs"}`))
	if err != nil {
		t.Fatalf("kb_list docs: %v", err)
	}
	if strings.Contains(listOut, "doc-secret") || !strings.Contains(listOut, "doc-public") {
		t.Fatalf("kb_list docs unexpected output: %q", listOut)
	}

	// kb_update must fail closed when checkWrite is not wired.
	if _, err := c.Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"alpha","summary":"overwrite"}`)); !errors.Is(err, errWriteCheckUnavailable) {
		t.Fatalf("kb_update without checkWrite err = %v, want %v", err, errWriteCheckUnavailable)
	}

	// kb_relations must fail closed when checkWrite is not wired.
	callerCtx := kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Space: "main"})
	if _, err := c.Tool(callerCtx, "kb_relations", json.RawMessage(`{"kind":"projects","id":"alpha","relations_add":[{"kind":"related_to","to":"projects/alpha"}]}`)); !errors.Is(err, errWriteCheckUnavailable) {
		t.Fatalf("kb_relations without checkWrite err = %v, want %v", err, errWriteCheckUnavailable)
	}

	// memory_remember must fail closed under outwardReader=true.
	if _, err := c.Tool(callerCtx, "memory_remember", json.RawMessage(`{"text":"remember this"}`)); err == nil {
		t.Fatal("memory_remember succeeded without access policy")
	}

	// Even when outwardReader=false and checkWrite=nil, memory_remember must fail closed on checkWrite.
	cNoCheck := New(h, WithKnowledge(h.Knowledge), WithAccessPolicy(func(context.Context) bool { return false }, nil))
	if _, err := cNoCheck.Tool(callerCtx, "memory_remember", json.RawMessage(`{"text":"remember this"}`)); !errors.Is(err, errWriteCheckUnavailable) {
		t.Fatalf("memory_remember without checkWrite err = %v, want %v", err, errWriteCheckUnavailable)
	}

	// retire_memory with typed-nil CallerAuthority must fail closed with ErrRetireForbidden.
	cTypedNilAuth := New(h,
		WithKnowledge(h.Knowledge),
		WithAccessPolicy(func(context.Context) bool { return false }, func(context.Context, json.RawMessage) error { return nil }),
		WithCallerAuthority(typedNilAuthority),
	)
	if _, err := cTypedNilAuth.Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"alpha","retire_memory":[{"id":"rec-1"}]}`)); !errors.Is(err, ErrRetireForbidden) {
		t.Fatalf("retire_memory with typed-nil CallerAuthority err = %v, want ErrRetireForbidden", err)
	}
}

// TestWiredCollaboratorsDelegateDirectly verifies that all construction-time options delegate directly
// to their supplied closures and that CallerAuthorityFunc handles nil and non-nil functions safely.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	h := newHost(t)
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	tokyo := time.FixedZone("UTC+9", 9*3600)
	h.SetLocation(tokyo)

	var (
		kbCalls, outwardCalls, checkCalls, minutesCalls, recapCalls, rankCalls, authCalls int
	)
	checkSentinel := errors.New("blocked by policy")

	c := New(h,
		WithKnowledge(func(context.Context) (*kb.Engine, error) {
			kbCalls++
			return h.e, nil
		}),
		WithAccessPolicy(
			func(context.Context) bool {
				outwardCalls++
				return false
			},
			func(_ context.Context, _ json.RawMessage) error {
				checkCalls++
				return checkSentinel
			},
		),
		WithFormatting(
			func(_ context.Context, id string, _ *kb.Minutes) string {
				minutesCalls++
				return "minutes:" + id
			},
			func(_ context.Context, id string, _ *kb.DayRecap) string {
				recapCalls++
				return "recap:" + id
			},
			func(importance string, relevance int) string {
				rankCalls++
				return "[" + importance + "]"
			},
		),
		WithCallerAuthority(CallerAuthorityFunc(func(context.Context) (CallerFacts, error) {
			authCalls++
			return NewCallerFacts("main", true, false, ""), nil
		})),
	)

	if got := c.lang(ctx); got != i18n.En {
		t.Fatalf("lang() = %q, want %q", got, i18n.En)
	}
	if got := c.location(ctx); got != tokyo {
		t.Fatalf("location() = %v, want %v", got, tokyo)
	}
	if e, err := c.knowledge(ctx); err != nil || e != h.e {
		t.Fatalf("knowledge() = (%v, %v), want (%v, nil)", e, err, h.e)
	}
	if c.outwardReader(ctx) {
		t.Fatal("outwardReader() = true, want false")
	}
	if err := c.checkWrite(ctx, json.RawMessage(`{}`)); !errors.Is(err, checkSentinel) {
		t.Fatalf("checkWrite() = %v, want %v", err, checkSentinel)
	}
	if got := c.minutesActionLines(ctx, "m1", &kb.Minutes{}); got != "minutes:m1" {
		t.Fatalf("minutesActionLines() = %q, want %q", got, "minutes:m1")
	}
	if got := c.recapActionLines(ctx, "r1", &kb.DayRecap{}); got != "recap:r1" {
		t.Fatalf("recapActionLines() = %q, want %q", got, "recap:r1")
	}
	if got := c.listRank("P1", 80); got != "[P1]" {
		t.Fatalf("listRank() = %q, want %q", got, "[P1]")
	}
	if facts, err := c.callerAuthority.RetireCallerFacts(ctx); err != nil || !facts.isMain {
		t.Fatalf("RetireCallerFacts() = (%+v, %v), want isMain=true", facts, err)
	}
	if kbCalls != 1 || outwardCalls != 1 || checkCalls != 1 || minutesCalls != 1 || recapCalls != 1 || rankCalls != 1 || authCalls != 1 {
		t.Fatalf("unexpected delegation counts: kb=%d outward=%d check=%d minutes=%d recap=%d rank=%d auth=%d",
			kbCalls, outwardCalls, checkCalls, minutesCalls, recapCalls, rankCalls, authCalls)
	}

	// Nil CallerAuthorityFunc fails closed with empty CallerFacts and nil error.
	var nilAuth CallerAuthorityFunc
	if facts, err := nilAuth.RetireCallerFacts(ctx); err != nil || facts.conversation != "" || facts.isMain || facts.isLeader {
		t.Fatalf("nil CallerAuthorityFunc = (%+v, %v), want zero CallerFacts, nil", facts, err)
	}
}
