package inboxrun

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type approvalHostFake struct {
	owner      bool
	card       proto.Interaction
	cardOK     bool
	persisted  Config
	changed    bool
	finishOut  string
	finishErr  error
	finished   string
	now        time.Time
	persistErr error
}

func (h *approvalHostFake) OwnerAnswer(context.Context) bool { return h.owner }
func (h *approvalHostFake) PendingCard(string) (proto.Interaction, bool) {
	return h.card, h.cardOK
}
func (h *approvalHostFake) PersistConfig(_ context.Context, c Config) error {
	h.persisted = c
	return h.persistErr
}
func (h *approvalHostFake) SettingsChanged(context.Context) { h.changed = true }
func (h *approvalHostFake) Now() time.Time                  { return h.now }
func (h *approvalHostFake) FinishCard(_ context.Context, id, status string, _ proto.Resolution) (string, error) {
	h.finished = status
	return h.finishOut, h.finishErr
}

func allow() *bool { b := true; return &b }
func deny() *bool  { b := false; return &b }

func approvalCard(t *testing.T) proto.Interaction {
	t.Helper()
	cfg, err := DecodeSubmit([]byte(validDoc(t)))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Proposal{Config: cfg})
	return proto.Interaction{ID: CardPrefix + "t1", ToolInput: raw, ExpiresAt: time.Now().Add(time.Hour)}
}

func TestResolveCardApprovesAndPersists(t *testing.T) {
	h := &approvalHostFake{owner: true, card: approvalCard(t), cardOK: true, finishOut: "resolved", now: time.Now()}
	err := ResolveCard(context.Background(), h.card.ID, proto.Resolution{Allow: allow()}, h)
	if err != nil {
		t.Fatal(err)
	}
	if h.persisted.Rules == nil || len(h.persisted.Rules) != 1 {
		t.Fatalf("config not persisted: %+v", h.persisted)
	}
	if !h.changed || h.finished != "resolved" {
		t.Fatalf("changed=%v status=%s", h.changed, h.finished)
	}
}

func TestResolveCardDeclinesWithoutWrite(t *testing.T) {
	h := &approvalHostFake{owner: true, card: approvalCard(t), cardOK: true, finishOut: "resolved", now: time.Now()}
	err := ResolveCard(context.Background(), h.card.ID, proto.Resolution{Allow: deny()}, h)
	if err != nil {
		t.Fatal(err)
	}
	if h.persisted.Rules != nil || h.changed {
		t.Fatal("decline must not persist or notify")
	}
}

func TestResolveCardRejectsNonOwner(t *testing.T) {
	h := &approvalHostFake{owner: false}
	if err := ResolveCard(context.Background(), CardPrefix+"x", proto.Resolution{Allow: allow()}, h); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("want ErrOwnerOnly, got %v", err)
	}
}

func TestResolveCardRejectsExpiredOrMissing(t *testing.T) {
	old := approvalCard(t)
	old.ExpiresAt = time.Now().Add(-time.Hour)
	h := &approvalHostFake{owner: true, card: old, cardOK: true, now: time.Now()}
	if err := ResolveCard(context.Background(), old.ID, proto.Resolution{Allow: allow()}, h); !errors.Is(err, ErrCardStale) {
		t.Fatalf("expired: want ErrCardStale, got %v", err)
	}
	h2 := &approvalHostFake{owner: true, cardOK: false, now: time.Now()}
	if err := ResolveCard(context.Background(), CardPrefix+"missing", proto.Resolution{Allow: allow()}, h2); !errors.Is(err, ErrCardStale) {
		t.Fatalf("missing: want ErrCardStale, got %v", err)
	}
}

func TestResolveCardPersistFailureMarksFailed(t *testing.T) {
	h := &approvalHostFake{owner: true, card: approvalCard(t), cardOK: true, finishOut: "failed",
		now: time.Now(), persistErr: errors.New("db down")}
	err := ResolveCard(context.Background(), h.card.ID, proto.Resolution{Allow: allow()}, h)
	if !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("want ErrSettingsChanged, got %v", err)
	}
	if h.finished != "failed" {
		t.Fatalf("card must end failed, got %s", h.finished)
	}
}

func TestResolveCardRejectsForeignPrefix(t *testing.T) {
	h := &approvalHostFake{owner: true}
	if err := ResolveCard(context.Background(), "ix_outbound_settings_old", proto.Resolution{Allow: allow()}, h); !errors.Is(err, ErrCardStale) {
		t.Fatalf("foreign prefix: want ErrCardStale, got %v", err)
	}
}
