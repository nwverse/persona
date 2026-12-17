package inboxrun

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ApprovalHost is the root-package capability the card flow needs. The root
// Service implements it with its durable interaction store and owner checks;
// keeping the transaction here keeps the assistant root package thin.
type ApprovalHost interface {
	// OwnerAnswer proves the resolution came from the owner's own device.
	OwnerAnswer(ctx context.Context) bool
	// PendingCard returns the live in-memory card and whether it is still pending.
	PendingCard(id string) (proto.Interaction, bool)
	// PersistConfig validates and saves the approved document.
	PersistConfig(ctx context.Context, cfg Config) error
	// SettingsChanged notifies other components after a save.
	SettingsChanged(ctx context.Context)
	// FinishCard claims the card and records its outcome. A nil ApprovedSetting
	// finishes only the interaction; the document write already happened.
	FinishCard(ctx context.Context, id, status string, answer proto.Resolution) (outcome string, err error)
	// Now is the clock for expiry checks.
	Now() time.Time
}

// ErrCardStale mirrors the root's not-pending/expired rejection.
var ErrCardStale = errors.New("approval card is not pending")

// ResolveCard applies an owner answer to an automation document card. It is the
// component-side counterpart of the outbound settings resolver.
func ResolveCard(ctx context.Context, id string, r proto.Resolution, h ApprovalHost) error {
	if !h.OwnerAnswer(ctx) {
		return ErrOwnerOnly
	}
	if r.SelectedSender != "" || r.Always || r.EditedText != "" ||
		!(r.UserAllowed() || r.UserDenied() || r.Dismiss && r.Allow == nil) {
		return ErrInvalidAnswer
	}
	ix, ok := h.PendingCard(id)
	if !ok || !hasCardPrefix(id) || !h.Now().Before(ix.ExpiresAt) {
		return ErrCardStale
	}
	status := endStatus(r)
	if r.UserAllowed() {
		var p Proposal
		if err := json.Unmarshal(ix.ToolInput, &p); err != nil {
			return err
		}
		raw, err := json.Marshal(p.Config)
		if err != nil {
			return err
		}
		cfg, err := PrepareConfig(raw)
		switch {
		case err != nil:
			status = "failed"
		case h.PersistConfig(ctx, cfg) != nil:
			status = "failed"
		default:
			h.SettingsChanged(ctx)
		}
	}
	answer := proto.Resolution{Allow: r.Allow, Dismiss: r.Dismiss}
	outcome, err := h.FinishCard(ctx, id, status, answer)
	if err != nil {
		return err
	}
	if outcome == "" {
		return ErrCardStale
	}
	if outcome == "failed" {
		return ErrSettingsChanged
	}
	return nil
}

func hasCardPrefix(id string) bool {
	return len(id) > len(CardPrefix) && id[:len(CardPrefix)] == CardPrefix
}

// endStatus maps a resolution to the interaction terminal status.
func endStatus(r proto.Resolution) string {
	switch {
	case r.Cancel:
		return "cancelled"
	case r.Dismiss:
		return "dismissed"
	default:
		return "resolved"
	}
}

// Wire-level sentinel errors the root maps to its existing i18n errors.
var (
	ErrOwnerOnly       = errors.New("owner-only approval required")
	ErrInvalidAnswer   = errors.New("invalid approval answer")
	ErrSettingsChanged = errors.New("inbox automation settings changed while approving")
)
