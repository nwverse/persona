package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ChangeHistoryConsent drains publication before a stop, approval or selection
// edit takes effect. The revision also rejects an off/on pair during a read.
func (s *Store) ChangeHistoryConsent() func() {
	s.historyMu.Lock()
	s.historyRevision++
	return s.historyMu.Unlock
}

func (a historyAssets) HistoryRevision() uint64 {
	s := a.e.Store
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return s.historyRevision
}

func historyDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Handoff binds a verified account to the existing approval. This operation
// cannot approve a plan, clear STOP, or reset an old checkpoint.
func (a historyAssets) Handoff(ctx context.Context, source, owner string, media bool, confirmed *time.Time) (bool, error) {
	revision := a.HistoryRevision()
	if owner == "" || ctx.Err() != nil || a.ReadOnly() || !a.active(ctx, source, media) {
		return false, ErrHistoryNotApproved
	}
	p, ok, err := LoadHistoryPlan(a.DataDir(), source)
	if err != nil || !ok || p.Source() != source {
		return false, ErrHistoryNotApproved
	}
	account := historyDigest([]string{source, owner})
	if p.record.OwnerDigest != "" && p.record.OwnerDigest != account {
		return false, ErrHistoryNotApproved
	}
	sel, ret := a.e.HistorySelection()
	if sel.Stopgap() {
		return false, ErrHistorySelectionUnavailable
	}
	if p.ApprovedAt() == nil && confirmed == nil {
		return false, nil
	}
	if changed, err := p.Check(sel, ret); err != nil || changed.Changed {
		return false, ErrHistoryNotApproved
	}
	// The read plan already compares days, mine, mentions, both contexts
	// and bot filtering. Include policy the legacy read shape did not store.
	view := sel.HistoryView(source)
	digest := historyDigest([]any{account, media, view.Messages, ret.SourceAttachments(source)})
	if p.record.HandoffDigest == digest && p.record.OwnerDigest == account {
		return true, nil
	}
	if confirmed == nil {
		return false, nil
	}
	s := a.e.Store
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if ctx.Err() != nil || s.historyRevision != revision || !p.ApprovedAt().Equal(*confirmed) {
		return false, ErrHistoryNotApproved
	}
	p.record.OwnerDigest, p.record.HandoffDigest = account, digest
	if err := p.save(a.DataDir()); err != nil {
		return false, err
	}
	s.historyRevision++
	return true, nil
}

// CommitPage uses the same archive writer as the existing importer. Fetching
// images is outside the publication fence. Even an empty page must recheck
// consent and the previous checkpoint under that fence.
func (a historyAssets) CommitPage(ctx context.Context, page assistantwire.KBHistoryCommit) error {
	if page.Fence == nil || page.Window.Download != nil && !page.Media {
		return ErrHistoryNotApproved
	}
	facts := HistoryChatFacts(page.Read.Source, page.Read.Chat)
	id := ChatID(facts.Source, facts.ID)
	if page.Next.Connector != page.Read.Source || page.Next.Source != facts.Source || string(page.Next.SourceID) != facts.ID {
		return ErrHistoryNotApproved
	}
	_, err := a.writeHistory(ctx, page.Read, page.Messages, page.Window, func(publish func() (int, error)) (int, error) {
		// Recheck the account after the last potentially slow consent read.
		// Once locked, only the revision and local publication checks remain.
		if ok, err := a.Handoff(ctx, page.Read.Source, page.Owner, page.Media, nil); err != nil || !ok {
			return 0, ErrHistoryNotApproved
		}
		if _, err := a.Authorize(ctx, page.Read); err != nil {
			return 0, err
		}
		if err := page.Fence(nil); err != nil {
			return 0, err
		}
		s := a.e.Store
		s.historyMu.Lock()
		defer s.historyMu.Unlock()
		if page.Revision != s.historyRevision || !a.active(ctx, page.Read.Source, page.Media) {
			return 0, ErrHistoryNotApproved
		}
		previous, _, err := s.HistoryState(id)
		if err != nil || !reflect.DeepEqual(previous, page.Previous) {
			return 0, ErrHistoryNotApproved
		}
		var n int
		err = page.Fence(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			added, err := publish()
			if err != nil {
				return err
			}
			n = added
			page.Next.Written = previous.Written + n
			return a.PutHistoryState(id, page.Next)
		})
		return n, err
	})
	return err
}
