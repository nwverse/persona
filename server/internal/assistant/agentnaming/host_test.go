package agentnaming

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, one machine "mac" with no assistant
// conversations, and no fleet, archive, cards or models behind it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("agentnaming test: not faked")

func (fakeHost) Ask(context.Context, proto.Interaction) (proto.Resolution, error) {
	return proto.Resolution{}, errNoFake
}

func (fakeHost) FindAgent(context.Context, string, string) (assistantwire.Device, proto.Session, error) {
	return assistantwire.Device{}, proto.Session{}, errNoFake
}

func (fakeHost) FleetMachine(id string) (string, func(proto.Session) bool, bool) {
	if id != "mac" {
		return "", nil, false
	}
	return id, func(proto.Session) bool { return false }, true
}

func (fakeHost) IsMain(context.Context, string) bool { return false }

func (fakeHost) NamingPrefs(context.Context) (Prefs, bool) { return NewPrefs(true, 1, 0), true }

func (fakeHost) PublishSessions(string) {}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
}

type fakeDevices struct{ ports.Devices }

type fakeArchive struct {
	row proto.Session
	ok  bool
	err error
}

func (f fakeArchive) Lookup(context.Context, string, string) (proto.Session, bool, error) {
	return f.row, f.ok, f.err
}

type fakeDisplayPrefs struct {
	herdr bool
}

func (f fakeDisplayPrefs) UseHerdrTabName(context.Context) bool { return f.herdr }

type fakeInteractionPager struct {
	page db.InteractionPage
	err  error
}

func (f fakeInteractionPager) InteractionsPage(context.Context, db.InteractionQuery) (db.InteractionPage, error) {
	return f.page, f.err
}

type userSpokeHost struct {
	fakeHost
}

func (userSpokeHost) FindAgent(context.Context, string, string) (assistantwire.Device, proto.Session, error) {
	return assistantwire.Device{ID: "mac", Name: "Mac"}, proto.Session{SessionID: "s1", Title: "Claude Code"}, nil
}

func (userSpokeHost) Ask(context.Context, proto.Interaction) (proto.Resolution, error) {
	return proto.Resolution{}, cardanswer.ErrUserSpoke
}

// TestNilCollaboratorsFailClosed verifies that omitting WithCollaborators or wiring getters that return nil fails
// closed without panicking across every collaborator-backed path.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		opts []Option
	}{
		{name: "no_options", opts: nil},
		{name: "nil_option", opts: []Option{nil}},
		{name: "all_nil_getters", opts: []Option{WithCollaborators(nil, nil, nil, nil, nil)}},
		{
			name: "getters_returning_nil",
			opts: []Option{WithCollaborators(
				func() ports.Devices { return nil },
				func() *models.Component { return nil },
				func() ArchiveLookup { return nil },
				func() DisplayPrefs { return nil },
				func() InteractionPager { return nil },
			)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(fakeHost{platformtest.NewBase(t)}, tc.opts...)

			if c.fleetOn() {
				t.Fatal("fleetOn() = true, want false when devices collaborator is nil")
			}
			if c.SwitchedOff(ctx) {
				t.Fatal("SwitchedOff() = true, want false when models collaborator is nil")
			}
			if title, reason := c.NameFromDialogue(ctx, "Fix PDF export images", ""); title != "" || reason != "model_not_configured" {
				t.Fatalf("NameFromDialogue = (%q, %q), want (\"\", \"model_not_configured\")", title, reason)
			}
			if got := c.TabName(ctx, "Fix PDF export images", time.Second); got != "" {
				t.Fatalf("TabName = %q, want empty when models collaborator is nil", got)
			}
			if row, ok, err := c.archivedRow(ctx, "mac", "s1"); ok || err != nil || row.SessionID != "" {
				t.Fatalf("archivedRow = (%+v, %v, %v), want zero miss without error", row, ok, err)
			}
			if c.useHerdrTabName(ctx) {
				t.Fatal("useHerdrTabName() = true, want false when displayPrefs collaborator is nil")
			}
			if c.interactionPages() != nil {
				t.Fatal("interactionPages() != nil, want nil when interactionPages collaborator is nil")
			}
			if _, coverage, err := c.autonameReceiptCards(ctx, "mac", "self", "mac", "s1", time.Time{}, time.Time{}); err == nil || coverage != "unknown" {
				t.Fatalf("autonameReceiptCards = (coverage=%q, err=%v), want unknown + error", coverage, err)
			}
		})
	}
}

func TestWiredCollaboratorsAndUserSpoke(t *testing.T) {
	ctx := context.Background()
	archived := proto.Session{SessionID: "s-arch", Title: "Archived"}
	pager := fakeInteractionPager{page: db.InteractionPage{}}
	c := New(fakeHost{platformtest.NewBase(t)}, WithCollaborators(
		func() ports.Devices { return fakeDevices{} },
		nil,
		func() ArchiveLookup { return fakeArchive{row: archived, ok: true} },
		func() DisplayPrefs { return fakeDisplayPrefs{herdr: true} },
		func() InteractionPager { return pager },
	))

	if !c.fleetOn() {
		t.Fatal("fleetOn() = false, want true when devices collaborator is non-nil")
	}
	if !c.useHerdrTabName(ctx) {
		t.Fatal("useHerdrTabName() = false, want true from wired DisplayPrefs")
	}
	row, ok, err := c.autonameReceiptTarget(ctx, "mac", "s-arch")
	if err != nil || !ok || row.SessionID != archived.SessionID {
		t.Fatalf("autonameReceiptTarget = (%+v, %v, %v), want archived row", row, ok, err)
	}
	cards, coverage, err := c.autonameReceiptCards(ctx, "mac", "self", "mac", "s-arch", time.Time{}, time.Time{})
	if err != nil || coverage != "complete" || len(cards) != 0 {
		t.Fatalf("autonameReceiptCards = (%v, %q, %v), want empty complete", cards, coverage, err)
	}

	spoke := New(userSpokeHost{fakeHost{platformtest.NewBase(t)}})
	args, _ := json.Marshal(map[string]string{"machine": "mac", "session_id": "s1"})
	got, err := spoke.ToolAutoname(ctx, "mac", "self", args)
	if err != nil {
		t.Fatalf("ToolAutoname with ErrUserSpoke returned err = %v", err)
	}
	if !strings.Contains(got, "The user wrote in the conversation") {
		t.Fatalf("ToolAutoname with ErrUserSpoke = %q, want user-spoke notice", got)
	}
}
