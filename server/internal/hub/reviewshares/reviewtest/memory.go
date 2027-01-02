// Package reviewtest exercises the public and owner APIs through the Hub's real routing and transport.
//
//persona:layer testkit
package reviewtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewstore"
)

type memUnlockRecord struct {
	version  int
	inviteID string
}

type Memory struct {
	mu        sync.Mutex
	snapshots map[string]*reviewstore.ReviewSnapshot
	byHash    map[string]string
	assets    map[string]map[string]reviewstore.ReviewSnapshotAsset
	reviewers map[string]*reviewstore.ReviewReviewerIdentity
	byCookie  map[string]string
	unlocks   map[string]memUnlockRecord
	comments  map[string][]reviewstore.ReviewComment
	events    map[string][]reviewstore.ReviewCommentEvent
	invites   map[string][]reviewstore.ReviewSnapshotInvite
	digested  map[string]time.Time
}

func NewMemory() *Memory {
	return &Memory{
		snapshots: map[string]*reviewstore.ReviewSnapshot{},
		byHash:    map[string]string{},
		assets:    map[string]map[string]reviewstore.ReviewSnapshotAsset{},
		reviewers: map[string]*reviewstore.ReviewReviewerIdentity{},
		byCookie:  map[string]string{},
		unlocks:   map[string]memUnlockRecord{},
		comments:  map[string][]reviewstore.ReviewComment{},
		events:    map[string][]reviewstore.ReviewCommentEvent{},
		invites:   map[string][]reviewstore.ReviewSnapshotInvite{},
		digested:  map[string]time.Time{},
	}
}

func (m *Memory) CreateReviewSnapshot(_ context.Context, snap reviewstore.ReviewSnapshot, assets []reviewstore.ReviewSnapshotAsset) (reviewstore.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	snap.CreatedAt = now
	snap.UpdatedAt = now
	snap.HasPasscode = snap.PasscodeHash != ""
	snap.AssetCount = len(assets)
	cp := snap
	m.snapshots[snap.ID] = &cp
	m.byHash[snap.TokenHash] = snap.ID
	m.assets[snap.ID] = map[string]reviewstore.ReviewSnapshotAsset{}
	for _, a := range assets {
		a.SnapshotID = snap.ID
		a.CreatedAt = now
		m.assets[snap.ID][a.ID] = a
	}
	return cp, nil
}

func (m *Memory) ListReviewSnapshots(ctx context.Context, sourceMachine, sourceSession string) ([]reviewstore.ReviewSnapshot, error) {
	return m.ListReviewSnapshotsScoped(ctx, sourceMachine, sourceSession, reviewstore.ReviewSnapshotListScope{})
}

func (m *Memory) ListReviewSnapshotsScoped(_ context.Context, sourceMachine, sourceSession string, scope reviewstore.ReviewSnapshotListScope) ([]reviewstore.ReviewSnapshot, error) {
	if scope.RestrictToAllowed && len(scope.AllowedMachines) == 0 {
		return []reviewstore.ReviewSnapshot{}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []reviewstore.ReviewSnapshot
	for _, s := range m.snapshots {
		if sourceMachine != "" && s.SourceMachine != sourceMachine {
			continue
		}
		if sourceSession != "" && s.SourceSession != sourceSession {
			continue
		}
		if scope.RestrictToAllowed && (s.SourceMachine == "" || !slices.Contains(scope.AllowedMachines, s.SourceMachine)) {
			continue
		}
		if len(scope.ExcludedMachines) > 0 && slices.Contains(scope.ExcludedMachines, s.SourceMachine) {
			continue
		}
		cp := *s
		m.populateCountsLocked(&cp)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b reviewstore.ReviewSnapshot) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

func (m *Memory) ReviewSnapshotByID(_ context.Context, id string) (*reviewstore.ReviewSnapshot, []reviewstore.ReviewSnapshotAsset, []reviewstore.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, nil, nil, reviewstore.ErrReviewNotFound
	}
	cp := *s
	var assets []reviewstore.ReviewSnapshotAsset
	for _, a := range m.assets[id] {
		a.Data = nil
		assets = append(assets, a)
	}
	comments := append([]reviewstore.ReviewComment(nil), m.comments[id]...)
	m.populateCountsLocked(&cp)
	return &cp, assets, comments, nil
}

func (m *Memory) populateCountsLocked(s *reviewstore.ReviewSnapshot) {
	s.AssetCount = len(m.assets[s.ID])
	s.CommentCount = len(m.comments[s.ID])
	unread, openCnt, resolvedCnt := 0, 0, 0
	for _, c := range m.comments[s.ID] {
		role := c.AuthorRole
		if role == "" {
			role = "reviewer"
		}
		if role == "reviewer" {
			if s.OwnerSeenAt == nil || c.CreatedAt.After(*s.OwnerSeenAt) {
				unread++
			}
			if c.ParentID == nil {
				switch c.ResolutionStatus {
				case "", "open", "in_progress":
					openCnt++
				case "resolved", "wontfix":
					resolvedCnt++
				}
			}
		}
	}
	s.UnreadCommentCount = unread
	s.OpenCommentCount = openCnt
	s.ResolvedCommentCount = resolvedCnt
}

func (m *Memory) ReviewSnapshotByTokenHash(_ context.Context, tokenHash string) (*reviewstore.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byHash[tokenHash]
	if !ok {
		return nil, reviewstore.ErrReviewNotFound
	}
	cp := *m.snapshots[id]
	return &cp, nil
}

func (m *Memory) UpdateReviewSnapshot(_ context.Context, id string, upd reviewstore.ReviewSnapshotUpdate) (*reviewstore.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, reviewstore.ErrReviewNotFound
	}
	if upd.Title != nil {
		s.Title = *upd.Title
	}
	if upd.Locked != nil {
		s.Locked = *upd.Locked
	}
	if upd.PasscodeHash != nil {
		s.PasscodeHash = *upd.PasscodeHash
		s.HasPasscode = s.PasscodeHash != ""
	}
	if upd.BumpPasscode {
		s.PasscodeVersion++
	}
	if upd.ClearExpiry {
		s.ExpiresAt = nil
	} else if upd.ExpiresAt != nil {
		t := *upd.ExpiresAt
		s.ExpiresAt = &t
	}
	s.UpdatedAt = time.Now().UTC()
	cp := *s
	cp.CommentCount = len(m.comments[id])
	cp.AssetCount = len(m.assets[id])
	return &cp, nil
}

func (m *Memory) RevokeReviewSnapshot(_ context.Context, id string) (*reviewstore.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, reviewstore.ErrReviewNotFound
	}
	if s.RevokedAt == nil {
		now := time.Now().UTC()
		s.RevokedAt = &now
	}
	s.UpdatedAt = time.Now().UTC()
	cp := *s
	cp.CommentCount = len(m.comments[id])
	cp.AssetCount = len(m.assets[id])
	return &cp, nil
}

func (m *Memory) ReviewSnapshotAssetsMeta(_ context.Context, snapshotID string) ([]reviewstore.ReviewSnapshotAsset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []reviewstore.ReviewSnapshotAsset{}
	for _, a := range m.assets[snapshotID] {
		a.Data = nil
		out = append(out, a)
	}
	return out, nil
}

func (m *Memory) ReviewSnapshotAsset(_ context.Context, snapshotID, assetID string) (*reviewstore.ReviewSnapshotAsset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.assets[snapshotID][assetID]
	if !ok {
		return nil, reviewstore.ErrReviewNotFound
	}
	return &a, nil
}

func (m *Memory) ReviewReviewerByCookieHash(_ context.Context, cookieHash string) (*reviewstore.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byCookie[cookieHash]
	if !ok {
		return nil, nil
	}
	r := m.reviewers[id]
	r.LastSeenAt = time.Now().UTC()
	cp := *r
	return &cp, nil
}

func (m *Memory) CreateReviewReviewer(_ context.Context, id, cookieHash string) (*reviewstore.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	r := &reviewstore.ReviewReviewerIdentity{
		ID: id, CookieHash: cookieHash, CreatedAt: now, UpdatedAt: now, LastSeenAt: now,
	}
	m.reviewers[id] = r
	m.byCookie[cookieHash] = id
	cp := *r
	return &cp, nil
}

func (m *Memory) UpdateReviewReviewerName(_ context.Context, snapshotID, reviewerID, displayName string) (*reviewstore.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.reviewers[reviewerID]
	if !ok {
		return nil, errors.New("reviewer missing")
	}
	r.DisplayName = displayName
	r.UpdatedAt = time.Now().UTC()
	if snapshotID != "" {
		cs := m.comments[snapshotID]
		for i := range cs {
			if cs[i].ReviewerID == reviewerID {
				cs[i].AuthorName = displayName
			}
		}
	}
	cp := *r
	return &cp, nil
}

func (m *Memory) IsReviewUnlocked(_ context.Context, snapshotID, reviewerID string, passcodeVersion int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.unlocks[snapshotID+":"+reviewerID]
	if !ok || rec.version != passcodeVersion {
		return false, nil
	}
	if rec.inviteID == "" {
		return true, nil
	}
	now := time.Now().UTC()
	for _, inv := range m.invites[snapshotID] {
		if inv.ID == rec.inviteID {
			return inv.BypassPasscode && inv.RevokedAt == nil && (inv.ExpiresAt == nil || now.Before(*inv.ExpiresAt)), nil
		}
	}
	return false, nil
}

func (m *Memory) RecordReviewUnlock(_ context.Context, snapshotID, reviewerID string, passcodeVersion int, inviteID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := snapshotID + ":" + reviewerID
	if prev, ok := m.unlocks[key]; ok && inviteID != "" && prev.version == passcodeVersion && prev.inviteID == "" {
		return nil
	}
	m.unlocks[key] = memUnlockRecord{version: passcodeVersion, inviteID: inviteID}
	return nil
}

func (m *Memory) ReviewComments(_ context.Context, snapshotID, viewerReviewerID string) ([]reviewstore.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]reviewstore.ReviewComment, 0, len(m.comments[snapshotID]))
	for _, c := range m.comments[snapshotID] {
		if c.Visibility == "internal" {
			continue
		}
		c.IsMine = viewerReviewerID != "" && c.ReviewerID != "" && c.ReviewerID == viewerReviewerID
		out = append(out, c)
	}
	return out, nil
}

func (m *Memory) CreateReviewComment(_ context.Context, c reviewstore.ReviewComment) (reviewstore.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ParentID != nil && *c.ParentID != "" {
		found := false
		for _, existing := range m.comments[c.SnapshotID] {
			if existing.ID == *c.ParentID {
				found = true
				break
			}
		}
		if !found {
			return reviewstore.ReviewComment{}, reviewstore.ErrReviewCommentParent
		}
	}
	for _, existing := range m.comments[c.SnapshotID] {
		if existing.ID == c.ID && existing.ReviewerID == c.ReviewerID {
			return existing, reviewstore.ErrReviewCommentExists
		}
	}
	if c.AuthorRole == "" {
		c.AuthorRole = "reviewer"
	}
	if c.Visibility == "" {
		c.Visibility = "public"
	}
	if c.ResolutionStatus == "" {
		c.ResolutionStatus = "open"
	}
	now := time.Now().UTC()
	c.CreatedAt = now
	c.UpdatedAt = now
	c.IsMine = c.ReviewerID != ""
	m.comments[c.SnapshotID] = append(m.comments[c.SnapshotID], c)
	if c.ParentID != nil && *c.ParentID != "" && c.EventID != "" {
		m.events[c.SnapshotID] = append(m.events[c.SnapshotID], reviewstore.ReviewCommentEvent{
			ID:         c.EventID,
			SnapshotID: c.SnapshotID,
			CommentID:  *c.ParentID,
			ActorRole:  c.AuthorRole,
			ActorName:  c.AuthorName,
			EventKind:  "reply",
			Note:       c.Body,
			CreatedAt:  now,
		})
	}
	if c.AuthorRole == "owner" {
		m.digested[c.ID] = now
	}
	return c, nil
}

func (m *Memory) UpdateReviewCommentResolution(_ context.Context, snapshotID, commentID string, upd reviewstore.ReviewCommentResolutionUpdate) (*reviewstore.ReviewComment, *reviewstore.ReviewCommentEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cs := m.comments[snapshotID]
	for i := range cs {
		if cs[i].ID != commentID {
			continue
		}
		prev := cs[i].ResolutionStatus
		if prev == "" {
			prev = "open"
		}
		next := prev
		if upd.ResolutionStatus != nil && *upd.ResolutionStatus != "" {
			next = *upd.ResolutionStatus
		}
		note := cs[i].ResolutionNote
		if upd.ResolutionNote != nil {
			note = *upd.ResolutionNote
		}
		refSnap := cs[i].ResolvedInSnapshotID
		if upd.ResolvedInSnapshotID != nil {
			refSnap = *upd.ResolvedInSnapshotID
		}
		now := upd.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		cs[i].ResolutionStatus = next
		cs[i].ResolutionNote = note
		cs[i].ResolvedInSnapshotID = refSnap
		cs[i].UpdatedAt = now
		if next == "resolved" || next == "wontfix" {
			cs[i].ResolvedBy = upd.ResolvedBy
			t := now
			cs[i].ResolvedAt = &t
		} else {
			cs[i].ResolvedAt = nil
		}
		kind := "resolution_note"
		refSession := ""
		evNote := note
		if upd.HandoffSessionID != nil && *upd.HandoffSessionID != "" {
			kind = "handoff_session"
			refSession = *upd.HandoffSessionID
			if upd.ResolutionNote == nil {
				evNote = refSession
			}
		} else if upd.ResolvedInSnapshotID != nil && refSnap != "" {
			kind = "linked_snapshot"
		} else if upd.ResolutionStatus != nil && next != prev {
			kind = "status_change"
		}
		ev := reviewstore.ReviewCommentEvent{
			ID:            upd.EventID,
			SnapshotID:    snapshotID,
			CommentID:     commentID,
			ActorRole:     upd.ActorRole,
			ActorName:     upd.ActorName,
			EventKind:     kind,
			FromStatus:    prev,
			ToStatus:      next,
			Note:          evNote,
			RefSnapshotID: refSnap,
			RefSessionID:  refSession,
			CreatedAt:     now,
		}
		m.events[snapshotID] = append(m.events[snapshotID], ev)
		cp := cs[i]
		evCp := ev
		return &cp, &evCp, nil
	}
	return nil, nil, reviewstore.ErrReviewCommentNotFound
}

func (m *Memory) ReviewCommentEvents(_ context.Context, snapshotID string) ([]reviewstore.ReviewCommentEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]reviewstore.ReviewCommentEvent(nil), m.events[snapshotID]...), nil
}

func (m *Memory) CreateReviewInvite(_ context.Context, inv reviewstore.ReviewSnapshotInvite) (reviewstore.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.snapshots[inv.SnapshotID]; !ok {
		return reviewstore.ReviewSnapshotInvite{}, reviewstore.ErrReviewNotFound
	}
	inv.CreatedAt = time.Now().UTC()
	m.invites[inv.SnapshotID] = append(m.invites[inv.SnapshotID], inv)
	return inv, nil
}

func (m *Memory) ListReviewInvites(_ context.Context, snapshotID string) ([]reviewstore.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.invites[snapshotID]
	out := make([]reviewstore.ReviewSnapshotInvite, 0, len(src))
	for i := len(src) - 1; i >= 0; i-- {
		out = append(out, src[i])
	}
	return out, nil
}

func (m *Memory) ReviewInviteByID(_ context.Context, snapshotID, inviteID string) (*reviewstore.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inv := range m.invites[snapshotID] {
		if inv.ID == inviteID {
			cp := inv
			return &cp, nil
		}
	}
	return nil, reviewstore.ErrReviewNotFound
}

func (m *Memory) RevokeReviewInvite(_ context.Context, snapshotID, inviteID string) (*reviewstore.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.invites[snapshotID]
	for i := range list {
		if list[i].ID == inviteID {
			if list[i].RevokedAt == nil {
				now := time.Now().UTC()
				list[i].RevokedAt = &now
			}
			for key, rec := range m.unlocks {
				if strings.HasPrefix(key, snapshotID+":") && rec.inviteID == inviteID {
					delete(m.unlocks, key)
				}
			}
			cp := list[i]
			return &cp, nil
		}
	}
	return nil, reviewstore.ErrReviewNotFound
}

func (m *Memory) MarkReviewInviteUsed(_ context.Context, inviteID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	for snapID := range m.invites {
		for i := range m.invites[snapID] {
			if m.invites[snapID][i].ID == inviteID {
				t := at.UTC()
				m.invites[snapID][i].LastUsedAt = &t
				return nil
			}
		}
	}
	return nil
}

func (m *Memory) PendingReviewCommentDigests(_ context.Context, createdBefore time.Time, limit int) ([]reviewstore.ReviewCommentDigestBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if createdBefore.IsZero() {
		createdBefore = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	now := time.Now().UTC()
	type row struct {
		snap    reviewstore.ReviewSnapshot
		comment reviewstore.ReviewComment
	}
	var rows []row
	for snapID, cs := range m.comments {
		snap, ok := m.snapshots[snapID]
		if !ok || snap.RevokedAt != nil || (snap.ExpiresAt != nil && !now.Before(*snap.ExpiresAt)) {
			continue
		}
		for _, c := range cs {
			if c.AuthorRole == "owner" {
				continue
			}
			if _, ok := m.digested[c.ID]; ok {
				continue
			}
			if c.CreatedAt.After(createdBefore) {
				continue
			}
			rows = append(rows, row{snap: *snap, comment: c})
		}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if !a.comment.CreatedAt.Equal(b.comment.CreatedAt) {
			if a.comment.CreatedAt.Before(b.comment.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.comment.ID, b.comment.ID)
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	var batches []reviewstore.ReviewCommentDigestBatch
	bySnap := map[string]int{}
	for _, r := range rows {
		idx, ok := bySnap[r.snap.ID]
		if !ok {
			idx = len(batches)
			bySnap[r.snap.ID] = idx
			batches = append(batches, reviewstore.ReviewCommentDigestBatch{Snapshot: r.snap})
		}
		batches[idx].Comments = append(batches[idx].Comments, r.comment)
	}
	return batches, nil
}

func (m *Memory) MarkReviewCommentsDigested(_ context.Context, commentIDs []string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	for _, id := range commentIDs {
		if _, exists := m.digested[id]; !exists {
			m.digested[id] = at.UTC()
		}
	}
	return nil
}

func (m *Memory) MarkReviewSnapshotSeen(_ context.Context, id string, at time.Time) (*reviewstore.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, reviewstore.ErrReviewNotFound
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	u := at.UTC()
	if s.OwnerSeenAt == nil || u.After(*s.OwnerSeenAt) {
		s.OwnerSeenAt = &u
	}
	cp := *s
	m.populateCountsLocked(&cp)
	return &cp, nil
}
