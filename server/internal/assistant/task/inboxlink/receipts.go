package inboxlink

import (
	"context"
	"errors"
	"maps"
	"sort"
	"sync"
	"time"
)

const (
	ForwardLedgerKey = "inbox.todo_forward.ledger"
	ForwardIntentKey = "inbox.todo_forward.pending"
	receiptLimit     = 2000
)

type ForwardStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

// ForwardRecord is one persisted idempotency entry keyed by (inbox_item_id, todo_id).
type ForwardRecord struct {
	InboxItemID  string    `json:"inbox_item_id"`
	TodoID       string    `json:"todo_id"`
	Last         string    `json:"last,omitempty"`
	CanonicalURL string    `json:"canonical_url,omitempty"`
	Status       string    `json:"status"`
	MachineID    string    `json:"machine_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	ClientMsgID  string    `json:"client_msg_id,omitempty"`
	WasResume    bool      `json:"was_resume,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	ForwardedAt  time.Time `json:"forwarded_at"`
}

// ForwardLedger serializes changes to two settings. The bounded receipt history
// can be pruned. An outstanding intent must survive until the receipt commits.
// A claim covers the whole item so changing the owning task cannot race a send.
type ForwardLedger struct {
	writes            sync.Mutex
	mu                sync.Mutex
	receipts, pending map[string]ForwardRecord
	active            map[string]bool
}

func ForwardKey(item, task string) string { return item + "\n" + task }

func (b *ForwardLedger) Load(ctx context.Context, st ForwardStore) error {
	b.mu.Lock()
	loaded := b.receipts != nil
	b.mu.Unlock()
	if loaded {
		return nil
	}
	b.writes.Lock()
	defer b.writes.Unlock()
	if b.receipts != nil {
		return nil
	}
	var history, pending map[string]ForwardRecord
	if st != nil {
		if _, err := st.Setting(ctx, ForwardLedgerKey, &history); err != nil {
			return err
		}
		if _, err := st.Setting(ctx, ForwardIntentKey, &pending); err != nil {
			return err
		}
	}
	if history == nil {
		history = make(map[string]ForwardRecord)
	}
	if pending == nil {
		pending = make(map[string]ForwardRecord)
	}
	for key, r := range history {
		intent, ok := pending[key]
		if ok && Terminal(r.Status) && intent.Last == r.Last {
			delete(pending, key)
		} else if !ok && r.Status == "uncertain" {
			// Older versions kept ambiguous sends in the receipt history alone.
			pending[key] = r
		}
	}
	b.mu.Lock()
	b.receipts, b.pending, b.active = history, pending, make(map[string]bool)
	b.mu.Unlock()
	return nil
}

func Terminal(status string) bool {
	switch status {
	case "forwarded", "queued", "resumed", "fallback":
		return true
	}
	return false
}

func (b *ForwardLedger) Claim(ctx context.Context, st ForwardStore, item, task, last string) (bool, *ForwardRecord, error) {
	if err := b.Load(ctx, st); err != nil {
		return false, nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[item] {
		return false, nil, nil
	}
	same := func(r ForwardRecord) bool {
		return r.InboxItemID == item && (last == "" || r.Last == "" || r.Last == last)
	}
	for _, r := range b.receipts {
		if same(r) && Terminal(r.Status) {
			return false, nil, nil
		}
	}
	var retry *ForwardRecord
	for _, r := range b.pending {
		if !same(r) {
			continue
		}
		if r.TodoID != task || r.SessionID == "" || r.MachineID == "" {
			return false, nil, nil
		}
		retry = &r
	}
	b.active[item] = true
	return true, retry, nil
}

// Intent pins the recipient before sending. Only a definite non-send may
// withdraw it without a terminal receipt.
func (b *ForwardLedger) Intent(ctx context.Context, st ForwardStore, r ForwardRecord, keep bool) error {
	b.writes.Lock()
	defer b.writes.Unlock()
	key := ForwardKey(r.InboxItemID, r.TodoID)
	next := maps.Clone(b.pending)
	if keep {
		if next == nil {
			next = make(map[string]ForwardRecord)
		}
		next[key] = r
	} else {
		delete(next, key)
	}
	if st != nil {
		if err := st.PutSetting(ctx, ForwardIntentKey, next); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.pending = next
	b.mu.Unlock()
	return nil
}

// Finish publishes a receipt only after storage accepts it. A failed write
// leaves the original intent available to the next pass, including on restart.
func (b *ForwardLedger) Finish(ctx context.Context, st ForwardStore, r ForwardRecord, persist bool) error {
	defer func() { b.mu.Lock(); delete(b.active, r.InboxItemID); b.mu.Unlock() }()
	if !persist {
		return nil
	}
	b.writes.Lock()
	defer b.writes.Unlock()
	if b.receipts == nil {
		return errors.New("todo forward ledger not loaded")
	}
	key := ForwardKey(r.InboxItemID, r.TodoID)
	next := maps.Clone(b.receipts)
	next[key] = r
	if len(next) > receiptLimit {
		pruneReceipts(next, receiptLimit)
	}
	if st != nil {
		if err := st.PutSetting(ctx, ForwardLedgerKey, next); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.receipts = next
	_, pending := b.pending[key]
	if Terminal(r.Status) {
		delete(b.pending, key)
	} else if r.Status == "uncertain" {
		b.pending[key] = r
	}
	b.mu.Unlock()
	if pending && Terminal(r.Status) && st != nil {
		// Load reconciles an interrupted cleanup against the terminal receipt.
		if err := st.PutSetting(ctx, ForwardIntentKey, b.pending); err != nil {
			return err
		}
	}
	return nil
}

// State returns a consistent view without exposing the mutable maps.
func (b *ForwardLedger) State(item, task string) (recorded, active bool, pending ForwardRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := ForwardKey(item, task)
	_, recorded = b.receipts[key]
	return recorded, b.active[item], b.pending[key]
}

func pruneReceipts(m map[string]ForwardRecord, keep int) {
	type entry struct {
		key string
		at  time.Time
	}
	list := make([]entry, 0, len(m))
	for k, v := range m {
		list = append(list, entry{key: k, at: v.ForwardedAt})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
	for i := keep; i < len(list); i++ {
		delete(m, list[i].key)
	}
}
