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
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, with no main conversation, no direction book,
// no to-dos and no tracks behind it, unless a test sets the field that says otherwise.
type fakeHost struct {
	*platformtest.FakeBase
	main        [2]string // the main conversation's machine and session
	directions  map[string]string
	unloaded    bool // the direction book cannot be read
	identities  DirectionIdentities
	identityErr error
	named       []string // the tool names ToolsNamed was asked for
}

func (*fakeHost) AuditFleetAutonomy(context.Context, string, string, string, string, string, string, json.RawMessage, json.RawMessage, string, json.RawMessage, proto.DecisionClass, func(context.Context) error) error {
	return nil
}

func (*fakeHost) CardWait() time.Duration { return time.Minute }

func (h *fakeHost) Direction(_ context.Context, id string) (string, bool, bool) {
	if h.unloaded {
		return "", false, false
	}
	name, ok := h.directions[id]
	return name, ok, true
}

func (*fakeHost) DispatchScheduleGuard(context.Context, string, string) error { return nil }

func (*fakeHost) EnsureTodosLoaded(context.Context) error { return nil }

func (*fakeHost) InternalFleetAutonomyCallerOK(context.Context, string, string) bool { return false }

func (*fakeHost) IsGuest(context.Context, string, string) bool { return false }

func (*fakeHost) IsPageRoutineConversation(context.Context, string, string) bool { return false }

func (*fakeHost) KnownSpace(context.Context, string) (string, error) { return "", nil }

func (h *fakeHost) Identities(context.Context) (DirectionIdentities, error) {
	if h.identityErr != nil {
		return nil, h.identityErr
	}
	if h.identities != nil {
		return h.identities, nil
	}
	return testDirectionIdentities{dirs: map[string]string{}, of: map[string]string{}}, nil
}

// testDirectionIdentities is a configurable registry view; absent entries fall back to the id itself for the
// no-handover tests.
type testDirectionIdentities struct {
	// dirs maps a known fixed id to its current lead conversation.
	dirs map[string]string
	// of maps a conversation spelling to the direction it leads.
	of map[string]string
}

func (t testDirectionIdentities) Of(id string) string {
	if fixed, ok := t.of[id]; ok {
		return fixed
	}
	if _, ok := t.dirs[id]; ok {
		return id
	}
	return ""
}

func (t testDirectionIdentities) Lead(id string) (string, bool) {
	lead, ok := t.dirs[id]
	return lead, ok
}

func (h *fakeHost) MainOn(_ context.Context, machine, session string) bool {
	return h.main == [2]string{machine, session}
}

func (*fakeHost) OwnerTurnTexts(context.Context, string, string) ([]string, bool) { return nil, false }

func (*fakeHost) TodoTitle(string) (string, bool) { return "", false }

func (*fakeHost) TodosChanged(context.Context) {}

func (h *fakeHost) ToolsNamed(_ context.Context, names ...string) []proto.Tool {
	h.named = append(h.named, names...)
	tools := make([]proto.Tool, 0, len(names))
	for _, n := range names {
		tools = append(tools, proto.Tool{Name: n})
	}
	return tools
}

func (*fakeHost) TrackTitle(context.Context, string) (string, bool) { return "", false }

func (*fakeHost) WaitPreparedCard(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
	return approval.Outcome{}, nil
}

func (*fakeHost) WatchesChanged(context.Context) {}

var _ Host = (*fakeHost)(nil)

// The component is made from a Host alone: it keeps the Host it was given, names its two route modules as the root
// registered them, and offers the external source tools to the main conversation on its machine alone.
func TestNewTakesNoService(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), main: [2]string{"server", "main"}}
	c := New(h)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if got, want := c.SourceRoutes().Name(), seam.NewModuleName("external-sources"); got != want {
		t.Fatalf("source routes module %v, want %v", got, want)
	}
	if got, want := c.WatchRoutes().Name(), seam.NewModuleName("external-watches"); got != want {
		t.Fatalf("watch routes module %v, want %v", got, want)
	}
	for _, tc := range []struct {
		machine, session string
		want             bool
	}{{"server", "main", true}, {"server", "side", false}, {"other", "main", false}, {"", "main", false}, {"server", "", false}} {
		if got := c.ToolCaller(t.Context(), tc.machine, tc.session); got != tc.want {
			t.Errorf("ToolCaller(%q, %q) = %v, want %v", tc.machine, tc.session, got, tc.want)
		}
		if got := len(c.SourceTools(t.Context(), tc.machine, tc.session)) == 2; got != tc.want {
			t.Errorf("SourceTools(%q, %q) offered: %v, want %v", tc.machine, tc.session, got, tc.want)
		}
	}
	if !slices.Equal(h.named, []string{ReadTool, WriteTool}) {
		t.Fatalf("tools asked of the Host: %v", h.named)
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
func TestDirectionExistsUsesTheRegistry(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), identities: testDirectionIdentities{
		dirs: map[string]string{"dir_a": "dir_a", "dir_b": "dir_b"}, of: map[string]string{},
	}}
	c := New(h)
	for id, want := range map[assistantwire.ExternalTargetID]bool{"dir_a": true, "dir_b": true, "dir_c": false} {
		if got, err := c.DirectionExists(t.Context(), id); err != nil || got != want {
			t.Errorf("DirectionExists(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
	h.identityErr = errors.New("registry unavailable")
	if _, err := c.DirectionExists(t.Context(), "dir_a"); err == nil {
		t.Fatal("a failed registry read must be reported, not treated as missing")
	}
}

// A binding written with the lead conversation id is stored under the stable id; output names the current lead.
func TestDirectionBindingKeysFollowTheStableID(t *testing.T) {
	ids := testDirectionIdentities{dirs: map[string]string{"dir-x": "y"}, of: map[string]string{"y": "dir-x"}}
	h := &fakeHost{FakeBase: platformtest.NewBase(t), identities: ids}
	c := New(h)
	fixed, exists, err := c.resolveDirectionTarget(t.Context(), assistantwire.ExternalTargetDirection, "y")
	if err != nil || !exists || fixed != "dir-x" {
		t.Fatalf("resolve y = %q, %v, %v; want dir-x", fixed, exists, err)
	}
	// An already-stable id stays itself even when its original conversation now leads another direction.
	ids.of["x"] = "dir-z"
	if fixed, _, err := c.resolveDirectionTarget(t.Context(), assistantwire.ExternalTargetDirection, "dir-x"); err != nil || fixed != "dir-x" {
		t.Fatalf("stable dir-x rewritten to %q: %v", fixed, err)
	}
	binding := &assistantwire.ExternalBinding{TargetKind: assistantwire.ExternalTargetDirection, TargetID: "dir-x"}
	c.leadBinding(t.Context(), binding)
	if binding.TargetID != "y" {
		t.Fatalf("output target = %q, want current lead y", binding.TargetID)
	}
	// todo and watch targets are never converted.
	for _, kind := range []assistantwire.ExternalTargetKind{assistantwire.ExternalTargetTodo, assistantwire.ExternalTargetWatch} {
		got, exists, err := c.resolveDirectionTarget(t.Context(), kind, "todo_1")
		if err != nil || !exists || got != "todo_1" {
			t.Fatalf("%s target converted: %q %v %v", kind, got, exists, err)
		}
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
	c := New(h).WithLeaderCaller(func(_ context.Context, machine, session string) bool {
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
