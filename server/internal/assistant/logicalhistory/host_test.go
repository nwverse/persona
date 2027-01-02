package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, with no hub, machine, feed or logical
// conversation behind it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("logicalhistory test: not faked")

func (fakeHost) CachedFeed(string, []proto.FeedID) []assistantwire.FeedItem { return nil }

func (fakeHost) ConversationAvailable(context.Context, string, string) error { return nil }

func (fakeHost) HiddenFromExtension(context.Context, string) bool { return false }

func (fakeHost) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (fakeHost) IsMain(context.Context, string, string) bool { return false }

func (fakeHost) ListedSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (fakeHost) LogicalRewind(context.Context, string, devicewire.NodeCall) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (fakeHost) PresentFeed(context.Context, []assistantwire.FeedItem) {}

func (fakeHost) RawFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	return nil, nil
}

func (fakeHost) ReadPhysical(context.Context, string, string, any) (json.RawMessage, error) {
	return nil, errNoFake
}

func (fakeHost) Refusal(_ context.Context, code string) error { return errors.New(code) }

func (fakeHost) SupersedeQuotes(context.Context, string, []string) {}

func (fakeHost) Supervises(context.Context, string) bool { return false }

// testDevices wraps a fake ports.Devices as DeviceServices for unit tests that supply physical devices directly.
type testDevices struct {
	DeviceServices
	devs ports.Devices
}

func (d testDevices) DeviceLayer() ports.Devices { return d.devs }

func withTestDevices(devs ports.Devices) Option { return WithDeviceServices(testDevices{devs: devs}) }

// stubDevices implements identity Canonical on top of ports.Devices so fake test nodes that embed it do not panic
// when physicalLogicalConversation or canonical queries Canonical(machine).
type stubDevices struct{ ports.Devices }

func (stubDevices) Canonical(machine string) string { return machine }

// TestNilCollaboratorsFailClosed locks down construction with no options, a nil option, WithCollaborators(nil, nil),
// and nil-returning collaborator getters so every collaborator path degrades safely without panicking.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	cases := []struct {
		name string
		opts []Option
	}{
		{name: "no_options"},
		{name: "nil_option", opts: []Option{nil}},
		{name: "all_nil_collaborators", opts: []Option{WithCollaborators(nil, nil)}},
		{name: "nil_returning_getters", opts: []Option{WithCollaborators(
			func() *durablehistory.Component { return nil },
			func() ports.Hub { return nil },
		)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(fakeHost{platformtest.NewBase(t)}, tc.opts...)
			if got := c.canonical("mac-1"); got != "mac-1" {
				t.Fatalf("canonical = %q, want mac-1", got)
			}
			if conv, err := c.physicalLogicalConversation(ctx, nil, "mac-1", "chat"); conv != nil || err != nil {
				t.Fatalf("physicalLogicalConversation(nil store) = %v, %v; want nil, nil", conv, err)
			}
			c.historyRewound("mac-1", "chat")
			if c.hub() != nil {
				t.Fatal("hub() != nil")
			}
			if _, err := c.dispatchSessionRewind(ctx, "mac-1", devicewire.NodeCall{Method: assistantwire.DeviceSessionRewind}, nil); !errors.Is(err, errNoDevices) {
				t.Fatalf("dispatchSessionRewind without devices or hub = %v, want %v", err, errNoDevices)
			}
			if items, history, whole := c.readBack(ctx, "mac-1", "chat", nil, false, func([]proto.Item, bool) bool { return false }); len(items) != 0 || history != "" || whole {
				t.Fatalf("readBack without devices or hub = %v, %q, %v; want empty", items, history, whole)
			}
		})
	}
}

type canonicalAliasDevices struct {
	ports.Devices
}

func (canonicalAliasDevices) Canonical(machine string) string {
	if machine == "legacy-mac" {
		return "canon-mac"
	}
	return machine
}

type keyedLogicalStore struct {
	ports.LogicalConversationStore
	rows map[[2]string]*db.LogicalConversation
}

func (s keyedLogicalStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.rows[[2]string{machine, session}], nil
}

func TestWithCollaboratorsAndSunkHelpers(t *testing.T) {
	dh := durablehistory.New(nil)
	var activeHub ports.Hub = &toldHub{}
	c := New(
		fakeHost{platformtest.NewBase(t)},
		withTestDevices(canonicalAliasDevices{}),
		WithCollaborators(
			func() *durablehistory.Component { return dh },
			func() ports.Hub { return activeHub },
		),
	)
	if got := c.canonical("legacy-mac"); got != "canon-mac" {
		t.Fatalf("canonical(legacy-mac) = %q, want canon-mac", got)
	}
	wantConv := &db.LogicalConversation{MachineID: "canon-mac", SessionID: "chat-1"}
	st := keyedLogicalStore{rows: map[[2]string]*db.LogicalConversation{{"canon-mac", "chat-1"}: wantConv}}
	if got, err := c.physicalLogicalConversation(t.Context(), st, "legacy-mac", "chat-1"); err != nil || got != wantConv {
		t.Fatalf("physicalLogicalConversation via alias = %v, %v; want %v", got, err, wantConv)
	}
	c.historyRewound("canon-mac", "chat-1")
	select {
	case <-dh.Wakes():
	default:
		t.Fatal("historyRewound did not wake durablehistory.Component")
	}
	replacement := &toldHub{}
	activeHub = replacement
	if c.hub() != replacement {
		t.Fatal("hub() did not observe live getter update")
	}
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its route is
// the branch snapshot the apps read, and without a database it keeps a rewind's branch in its own book.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	if got, want := base.Patterns(), []string{assistantwire.RouteConversationBranch, assistantwire.RouteSessionContextDetail}; !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	ctx := t.Context()
	snap := db.ConversationBranchSnapshot{ID: "br_1", GroupID: "bg_1", MachineID: "server", SessionID: "main-chat",
		ReplacedItemID: "u1#0", Kind: proto.BranchKindEdit, Items: []proto.Item{{ID: "u1#0", Seq: 1, Text: "first"}}}
	if _, err := c.createPendingBranch(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if list, err := c.listCommittedBranches(ctx, "server", "main-chat"); err != nil || len(list) != 0 {
		t.Fatalf("a pending branch is listed before its rewind commits it: %v, %v", list, err)
	}
	if _, err := c.commitBranch(ctx, "br_1"); err != nil {
		t.Fatal(err)
	}
	list, err := c.listCommittedBranches(ctx, "server", "main-chat")
	if err != nil || len(list) != 1 || list[0].ID != "br_1" || list[0].VersionIndex != 1 || list[0].ItemCount != 1 {
		t.Fatalf("committed branches %+v, %v: want br_1 as version 1 of one item", list, err)
	}
	found, err := c.findArchivedBranchItem(ctx, "server", "main-chat", "u1#0")
	if err != nil || found == nil || found.Ref.BranchID != "br_1" || found.Ref.Total != 1 {
		t.Fatalf("archived item %+v, %v: want u1#0 found in br_1", found, err)
	}
}
