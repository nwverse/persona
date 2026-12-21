package driver

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// readSessionPage resolves a node-facing session id to its canonical rollout
// and slices the page. Sessions without a readable rollout (a fake/test
// app-server or a thread whose rollout is not flushed yet) page from the
// driver's in-memory live item log so session.items stays available.
func (d *Driver) readSessionPage(sid string, p traexstore.PageParams) (traexstore.Page, string, error) {
	threadID := d.identity.ResolveThread(sid)
	page, history, err := d.store.ReadPage(threadID, p)
	if err == nil {
		liveLog := d.liveLogSnapshot(sid, threadID)
		if len(liveLog) == 0 {
			return page, history, nil
		}
		maxLiveSeq := liveLog[len(liveLog)-1].Seq
		if !page.MoreAfter && p.BeforeSeq == 0 && p.ThroughSeq == 0 && page.ToSeq >= maxLiveSeq {
			return page, history, nil
		}
		diskItems, _, partial, tailErr := d.store.Tail(threadID, 0, 1)
		if tailErr != nil && !partial {
			return page, history, nil
		}
		merged := mergeDiskAndLive(diskItems, liveLog)
		if len(merged) == len(diskItems) {
			return page, history, nil
		}
		return traexstore.PageItems(merged, p), history, nil
	}
	if !errors.Is(err, traexstore.ErrSessionNotFound) {
		return traexstore.Page{}, "", err
	}

	// No rollout backs this id: page the live log only when the driver tracks
	// the session (a fake/test app-server or a not-yet-flushed thread). A
	// completely unknown id stays not-found.
	st := d.resolveState(sid)
	if st == nil {
		st = d.resolveState(threadID)
	}
	if st == nil {
		return traexstore.Page{}, "", traexstore.ErrSessionNotFound
	}
	d.mu.Lock()
	log := make([]runtimesdk.SessionItem, len(st.log))
	copy(log, st.log)
	d.mu.Unlock()
	return traexstore.PageItems(log, p), "", nil
}

func (d *Driver) liveLogSnapshot(sid, threadID string) []runtimesdk.SessionItem {
	st := d.resolveState(sid)
	if st == nil {
		st = d.resolveState(threadID)
	}
	if st == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(st.log) == 0 {
		return nil
	}
	log := make([]runtimesdk.SessionItem, len(st.log))
	copy(log, st.log)
	return log
}

func mergeDiskAndLive(disk, live []runtimesdk.SessionItem) []runtimesdk.SessionItem {
	diskTip := int64(0)
	seenIDs := make(map[string]struct{}, len(disk))
	for _, it := range disk {
		if it.Seq > diskTip {
			diskTip = it.Seq
		}
		if it.ID != "" {
			seenIDs[it.ID] = struct{}{}
		}
	}
	var tail []runtimesdk.SessionItem
	for _, it := range live {
		if it.Seq <= diskTip {
			continue
		}
		if it.ID != "" {
			if _, ok := seenIDs[it.ID]; ok {
				continue
			}
			seenIDs[it.ID] = struct{}{}
		}
		tail = append(tail, it)
	}
	if len(tail) == 0 {
		return disk
	}
	merged := make([]runtimesdk.SessionItem, 0, len(disk)+len(tail))
	merged = append(merged, disk...)
	merged = append(merged, tail...)
	return merged
}

// itemsResponse builds the canonical session.items result. The field set follows
// integrations/runtime-sdk/lib/items.js page(): range requests carry "more"
// plus from_seq/to_seq; after_seq catch-up carries from_seq equal to the
// requested cursor and has_more:false; backward windows carry has_more and the
// truthful window to_seq. more_after is emitted whenever newer items exist so
// callers can continue forward.
func itemsResponse(page traexstore.Page, history string, p itemsParams) map[string]any {
	resp := map[string]any{
		"items":      page.Items,
		"to_seq":     page.ToSeq,
		"has_more":   page.HasMore,
		"more_after": page.MoreAfter,
	}
	if history != "" {
		resp["history"] = history
	}
	switch {
	case p.ThroughSeq > 0:
		resp["more"] = page.More
		resp["from_seq"] = page.FromSeq
	case p.AfterSeq != nil:
		// Echo the requested cursor, including explicit 0, so callers can
		// distinguish the oldest-page request from a backward default.
		resp["from_seq"] = *p.AfterSeq
	}
	return resp
}

// historyCursor is the opaque keyset token for sessions.history pagination. It
// encodes the last emitted row's (updated time, session id); ordering is
// updated_at descending with session_id ascending.
type historyCursor struct {
	T string `json:"t"`
	I string `json:"i"`
}

func encodeHistoryCursor(updated time.Time, id string) string {
	raw, _ := json.Marshal(historyCursor{T: updated.UTC().Format(time.RFC3339Nano), I: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeHistoryCursor(token string) (time.Time, string, bool) {
	if token == "" {
		return time.Time{}, "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		// Some clients may send standard base64 with padding.
		if raw, err = base64.StdEncoding.DecodeString(token); err != nil {
			return time.Time{}, "", false
		}
	}
	var c historyCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.T == "" {
		return time.Time{}, "", false
	}
	t, err := time.Parse(time.RFC3339Nano, c.T)
	if err != nil {
		return time.Time{}, "", false
	}
	return t, c.I, true
}

// rowTime returns the active time used for history ordering/windowing. The row
// carries UpdatedAt; malformed/empty values fall back to StartedAt.
func rowTime(row runtimesdk.SessionRow) time.Time {
	for _, s := range []string{row.UpdatedAt, row.StartedAt} {
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
