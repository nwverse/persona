package federation

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
)

// PeerPinSeenStore is the narrow optional persistence surface implemented by *db.DB for
// atomic CAS updates of a peer's observed metadata and verified SPKI pins.
type PeerPinSeenStore interface {
	UpdatePeerSeenWithPins(ctx context.Context, p db.Peer) (bool, error)
}

// ApplyDirectPeerRecordPins applies an incoming mesh record's (fp, fp_next) onto a paired peer ONLY when
// the record arrived directly over that peer's own authenticated TLS-pinned link (fromHubID == recHubID).
// Relayed gossip records (fromHubID != recHubID or empty) never mutate peer pins.
func ApplyDirectPeerRecordPins(fromHubID, recHubID string, p db.Peer, recFP, recFPNext string) (db.Peer, bool) {
	if fromHubID == "" || fromHubID != recHubID {
		return p, false
	}
	newFP, newFPNext, changed := link.ApplyPinAnnouncement(p.FP, p.FPNext, recFP, recFPNext)
	if !changed {
		return p, false
	}
	p.FP, p.FPNext = newFP, newFPNext
	return p, true
}

// applyDirectDuplicatePeerPinsLocked authenticates and applies a paired peer's SPKI pin update from a
// same-(Epoch,Rev) duplicate record ONLY when it arrived directly over that peer's TLS-pinned link
// (fromHubID == rec.HubID). Stale older records (different Epoch or Rev) and relayed records are ignored.
// Caller holds h.mu.
func (h *peer) applyDirectDuplicatePeerPinsLocked(fromHubID string, cur, rec *Record) bool {
	if fromHubID == "" || rec == nil || fromHubID != rec.HubID || cur == nil || rec.Epoch != cur.Epoch || rec.Rev != cur.Rev {
		return false
	}
	p, paired := h.peers[rec.HubID]
	if !paired {
		return false
	}
	updated, pinChanged := ApplyDirectPeerRecordPins(fromHubID, rec.HubID, p, rec.FP, rec.FPNext)
	if !pinChanged {
		return false
	}
	h.peers[rec.HubID] = updated
	h.queuePeerSeenLocked(updated, rec.Name, rankEndpoints(slices.Concat(rec.Endpoints, rec.PlainEndpoints)))
	return true
}

// applyPeerRecordUpdateLocked updates a paired peer's authenticated SPKI pins (only when fromHubID == rec.HubID)
// and queues metadata persistence after rec replaced cur under h.mu.
func (h *peer) applyPeerRecordUpdateLocked(fromHubID string, cur, rec *Record) {
	p, paired := h.peers[rec.HubID]
	if !paired {
		return
	}
	updated, pinChanged := ApplyDirectPeerRecordPins(fromHubID, rec.HubID, p, rec.FP, rec.FPNext)
	if pinChanged {
		p = updated
		h.peers[rec.HubID] = p
	}
	if pinChanged || cur == nil || cur.Name != rec.Name ||
		!slices.Equal(cur.Endpoints, rec.Endpoints) || !slices.Equal(cur.PlainEndpoints, rec.PlainEndpoints) {
		h.queuePeerSeenLocked(p, rec.Name, rankEndpoints(slices.Concat(rec.Endpoints, rec.PlainEndpoints)))
	}
}

// ResolvedMemberPins chooses the authoritative (fp, fp_next) for a mesh member advertised to clients.
// For directly paired peers with a pinned key (paired && p.FP != ""), authenticated peer pins always win
// over raw gossiped record fields. For unpaired multi-hop members, recFPNext is scrubbed with link.ValidPin.
func ResolvedMemberPins(p db.Peer, paired bool, recFP, recFPNext string) (fp, fpNext string) {
	if paired && strings.TrimSpace(p.FP) != "" {
		fp = strings.TrimSpace(p.FP)
		fpNext = strings.TrimSpace(p.FPNext)
	} else {
		fp = strings.TrimSpace(recFP)
		fpNext = strings.TrimSpace(recFPNext)
	}
	if fp == "" || fpNext == fp || !link.ValidPin(fpNext) {
		fpNext = ""
	}
	return fp, fpNext
}

// FlushPeerSeen persists coalesced peer metadata and verified SPKI pin updates from seenPending.
// If a newer pending update arrived while the DB write was in flight, the stale update never overwrites
// peers or seenPending (preventing a race from reverting a concurrent prepare/commit).
func (h *peer) FlushPeerSeen(ctx context.Context) { h.flushPeerSeen(ctx) }

func (h *peer) flushPeerSeen(ctx context.Context) {
	h.flushPeerSeenWithStore(ctx, h.peerStore())
}

func (h *peer) flushPeerSeenWithStore(ctx context.Context, ps PeerStore) {
	h.mu.Lock()
	pending := make(map[string]db.Peer, len(h.seenPending))
	for id, update := range h.seenPending {
		pending[id] = update
	}
	clear(h.seenPending)
	h.mu.Unlock()
	if ps == nil {
		return
	}
	for id, update := range pending {
		h.mu.Lock()
		current, ok := h.peers[id]
		h.mu.Unlock()
		if !ok || !samePairing(current, update) {
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var err error
		changed := true
		if pinStore, ok := ps.(PeerPinSeenStore); ok {
			changed, err = pinStore.UpdatePeerSeenWithPins(writeCtx, update)
		} else {
			changed, err = flushPeerSeenFallback(writeCtx, ps, update)
		}
		cancel()
		if err == nil && !changed {
			continue
		}
		h.mu.Lock()
		if p, ok := h.peers[id]; ok && samePairing(p, update) {
			if _, newer := h.seenPending[id]; !newer {
				if err == nil {
					p.Name, p.Endpoints, p.FP, p.FPNext = update.Name, update.Endpoints, update.FP, update.FPNext
					h.peers[id] = p
				} else {
					meshPut(&h.seenPending, id, update)
				}
			}
		}
		h.mu.Unlock()
	}
}

func flushPeerSeenFallback(ctx context.Context, ps PeerStore, update db.Peer) (bool, error) {
	rows, err := ps.Peers(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.HubID != update.HubID {
			continue
		}
		if !samePairing(row, update) {
			return false, nil
		}
		if row.FP != update.FP || row.FPNext != update.FPNext {
			return true, ps.SavePeer(ctx, update)
		}
		return true, ps.UpdatePeerSeen(ctx, update.HubID, update.Name, update.Endpoints)
	}
	return false, nil
}

// reconcilePeerRecordLocked updates coalesced seen-pending metadata without mutating pins
// from gossiped snapshots. Caller holds h.mu.
func (h *peer) reconcilePeerRecordLocked(p db.Peer) {
	if r := h.records[p.HubID]; r != nil {
		eps := rankEndpoints(slices.Concat(r.Endpoints, r.PlainEndpoints))
		if p.Name != r.Name || !slices.Equal(p.Endpoints, eps) {
			h.queuePeerSeenLocked(p, r.Name, eps)
		}
	}
}

// queuePeerSeenLocked coalesces peer metadata writes (caller holds h.mu).
func (h *peer) queuePeerSeenLocked(p db.Peer, name string, endpoints []string) {
	p.Name, p.Endpoints = name, endpoints
	meshPut(&h.seenPending, p.HubID, p)
	if h.seenWake != nil {
		meshWake(h.seenWake)
	}
}

// forgetRecordLocked removes a topology record (caller holds h.mu).
func (h *peer) forgetRecordLocked(id string) {
	delete(h.records, id)
	delete(h.seenAt, id)
	h.dirty = true
}

// linkListLocked returns the sorted live links (caller holds h.mu).
func (h *peer) linkListLocked() []*Link {
	out := slices.AppendSeq(make([]*Link, 0, len(h.links)), maps.Values(h.links))
	slices.SortFunc(out, func(a, b *Link) int { return cmp.Compare(a.HubID, b.HubID) })
	return out
}
