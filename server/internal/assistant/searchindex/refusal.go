package searchindex

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
)

// The assistant store keeps one snapshot per index, written only on changed sweeps.
// Refusals are separate from cursors: even a refused first page has no indexed rows.
const refusalSetting = "assistant.search.refusals"

type searchRefusal struct {
	Key        string
	Version    int64
	Owner      [2]string
	Epoch      int64
	OwnerKnown bool
	History    string
	AfterSeq   int
}

type searchMissing struct {
	Version   int64
	History   string
	AfterSeq  int
	HasCursor bool `json:"HasCursor,omitempty"`
}

type refusalSnapshot struct {
	Reset   int64
	Rows    map[string]map[string]searchRefusal
	Missing map[string]map[string]searchMissing `json:"Missing,omitempty"`
}

// NewWithOwners resolves physical aliases against one cached logical snapshot per sweep.
func NewWithOwners(h Host, cached func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation), aliases func(string) []string, opts ...Option) *Component {
	c := New(h, opts...)
	c.search.owners = func() conversationhistory.LogicalLookup {
		_, index := cached()
		if index == nil {
			return nil
		}
		return conversationhistory.IndexLookup(index, aliases)
	}
	return c
}

func refusalOwner(lookup conversationhistory.LogicalLookup, k searchKey) ([2]string, int64, bool) {
	if lookup == nil {
		return [2]string{}, 0, false
	}
	row, err := lookup(k.machine, k.session)
	if row == nil || err != nil {
		return [2]string{}, 0, err == nil
	}
	return [2]string{row.MachineID, row.SessionID}, row.Epoch, true
}

func (r searchRefusal) sameOwner(lookup conversationhistory.LogicalLookup, k searchKey) bool {
	owner, epoch, known := refusalOwner(lookup, k)
	return !known || owner == r.Owner && epoch == r.Epoch
}

func (x *searchIndex) clearRefusal(k searchKey) {
	if _, ok := x.refusal[k]; ok {
		delete(x.refusal, k)
		x.refusalsDirty = true
	}
}

func (x *searchIndex) clearMissing(k searchKey) {
	if _, ok := x.missingRev[k]; ok {
		delete(x.missingRev, k)
		x.refusalsDirty = true
	}
}

func (x *searchIndex) setMissing(k searchKey, ver int64) {
	if prev, ok := x.missingRev[k]; !ok || prev != ver {
		x.missingRev[k] = ver
		x.refusalsDirty = true
	}
}

func (c *Component) restoreRefusals(ctx context.Context, reset int64) bool {
	st := c.hostStore()
	if st == nil {
		return true
	}
	var snap refusalSnapshot
	if ok, err := st.Setting(ctx, refusalSetting, &snap); err != nil {
		c.hostLogf("assistant: search index: load refusals: %v", err)
		return false
	} else if !ok {
		return true
	} else if snap.Reset != reset {
		if len(snap.Rows) > 0 || len(snap.Missing) > 0 {
			c.search.mu.Lock()
			c.search.refusalsDirty = true
			c.search.mu.Unlock()
		}
		return true
	}

	keys := make(map[searchKey]struct{}, len(snap.Rows)+len(snap.Missing))
	for machine, sessions := range snap.Rows {
		for id := range sessions {
			keys[searchKey{machine, id}] = struct{}{}
		}
	}
	for machine, sessions := range snap.Missing {
		for id := range sessions {
			keys[searchKey{machine, id}] = struct{}{}
		}
	}

	mine := c.hostHello(ctx).Assistant.Machines
	fence := c.deletionFence()
	fence.Lock()
	defer fence.Unlock()
	// Check the deletion ledger under DeletionFence without holding search.mu: deletions cannot commit
	// concurrently while the fence is held, search.mu never spans DB IO, and transient ledger read errors
	// abort restore cleanly without dropping persisted entries or marking refusalsDirty.
	unavailable := map[searchKey]bool{}
	for k := range keys {
		if extwire.IsWebBundleReviewSession(k.session) {
			unavailable[k] = true
			continue
		}
		deleted, err := c.conversationDeleted(ctx, k.machine, k.session)
		if err != nil {
			c.hostLogf("assistant: search index: check refusal deletion: %v", err)
			return false
		}
		if deleted {
			unavailable[k] = true
		}
	}

	c.search.mu.Lock()
	defer c.search.mu.Unlock()
	for machine, sessions := range snap.Rows {
		for id, r := range sessions {
			k := searchKey{machine, id}
			if unavailable[k] {
				c.search.refusalsDirty = true
				continue
			}
			cur := c.search.cursors[k]
			if cur.history != r.History || cur.afterSeq != r.AfterSeq || (isMachineRefusalKey(r.Key) && slices.Contains(mine, machine)) {
				c.search.refusalsDirty = true
				continue
			}
			c.search.refusal[k] = r
		}
	}
	for machine, sessions := range snap.Missing {
		for id, m := range sessions {
			k := searchKey{machine, id}
			if unavailable[k] {
				c.search.refusalsDirty = true
				continue
			}
			cur, hasCur := c.search.cursors[k]
			if hasCur != m.HasCursor || cur.history != m.History || cur.afterSeq != m.AfterSeq {
				c.search.refusalsDirty = true
				continue
			}
			c.search.missingRev[k] = m.Version
		}
	}
	return true
}

func (c *Component) saveRefusals(ctx context.Context) {
	c.search.refusalSaveMu.Lock()
	defer c.search.refusalSaveMu.Unlock()
	c.search.mu.Lock()
	if !c.search.refusalsDirty || !c.search.loaded {
		c.search.mu.Unlock()
		return
	}
	snap := refusalSnapshot{Reset: c.search.reset, Rows: map[string]map[string]searchRefusal{}}
	for k, r := range c.search.refusal {
		if snap.Rows[k.machine] == nil {
			snap.Rows[k.machine] = map[string]searchRefusal{}
		}
		cur := c.search.cursors[k]
		r.History, r.AfterSeq = cur.history, cur.afterSeq
		snap.Rows[k.machine][k.session] = r
	}
	if len(c.search.missingRev) > 0 {
		snap.Missing = map[string]map[string]searchMissing{}
		for k, ver := range c.search.missingRev {
			if snap.Missing[k.machine] == nil {
				snap.Missing[k.machine] = map[string]searchMissing{}
			}
			cur, hasCur := c.search.cursors[k]
			snap.Missing[k.machine][k.session] = searchMissing{
				Version:   ver,
				History:   cur.history,
				AfterSeq:  cur.afterSeq,
				HasCursor: hasCur,
			}
		}
	}
	c.search.refusalsDirty = false
	c.search.mu.Unlock()
	st := c.hostStore()
	if st == nil {
		return
	}
	if err := st.PutSetting(ctx, refusalSetting, snap); err != nil {
		c.search.mu.Lock()
		c.search.refusalsDirty = true
		c.search.mu.Unlock()
		c.hostLogf("assistant: search index: save refusals: %v", err)
	}
}
