package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What a rewind takes out of a conversation does not get lost with it: the task signals of a supervision message are raised again
// while they stand, and the conversation that sent a message sees that it is gone.
//
// Which messages went is never taken from the rewind's answer, which may be lost, or come to a manager that has ended. Before a rewind
// reaches the computer the relayed messages the conversation has are written down (rewindsKey). SettleRewinds compares them with the
// transcript until each one is settled, and it is taken off the list then: so each is told once, also after a restart, a lost answer or
// the same request again. The signals come from toldKey, where each supervision message leaves them when it goes in.
const (
	rewindsKey = "assistant.rewinds"      // the conversations whose rewind is not settled, by id
	toldKey    = "assistant.rewind_told:" // and a conversation's id: what supervision messages told it
	// rewindSoon is how long the computer may take to say what it left out and what it holds.
	rewindSoon = 10 * time.Second
	// rewindSettles is how long a rewind that was asked for can still take a message out: longer than a turn takes to stop.
	rewindSettles = 5 * time.Minute
	rewindForget  = 30 * 24 * time.Hour
	toldMax       = 100
)

var errRewoundUnread = errors.New("the conversation could not be read to its rewound part")

type unsettledRewind struct {
	Machine  string           `json:"machine"`
	Asked    time.Time        `json:"asked"`
	Messages []relayedMessage `json:"messages"`
}

// relayedMessage is a message another conversation (From) or task supervision (From is "") put into a conversation.
type relayedMessage struct {
	ID   string    `json:"id"`
	From string    `json:"from,omitempty"`
	At   time.Time `json:"at"`
}

// toldMessage is a supervision message by its relay id, with its signals by the slot a newer one of the same task and kind takes.
type toldMessage struct {
	ID      string                     `json:"id"`
	At      time.Time                  `json:"at"`
	Signals map[string]json.RawMessage `json:"signals"`
}

type rewoundMessages struct {
	mu      sync.Mutex // the two settings values are read, changed and written under it
	digests sync.Locker
	raise   func(ctx context.Context, conversation string, signal json.RawMessage, told time.Time) bool
	tell    func(ctx context.Context, sender, conversation, id string, sent time.Time) bool
}

// WithRewound supplies what becomes of a message a rewind took out: raise raises one signal of a supervision message again, tell leaves
// the sender of a relayed one a notice. Each says whether that is kept; what is not is tried again. No supervision message is made
// while digests is locked: a signal is compared with the later messages and raised under it.
func WithRewound(digests sync.Locker, raise func(ctx context.Context, conversation string, signal json.RawMessage, told time.Time) bool, tell func(ctx context.Context, sender, conversation, id string, sent time.Time) bool) Option {
	return func(c *Component) { c.rewound.digests, c.rewound.raise, c.rewound.tell = digests, raise, tell }
}

// editSetting changes the settings value key; change says whether it did.
func editSetting[T any](ctx context.Context, c *Component, key string, change func(*T) bool) error {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	c.rewound.mu.Lock()
	defer c.rewound.mu.Unlock()
	var v T
	if _, err := st.Setting(ctx, key, &v); err != nil || !change(&v) {
		return err
	}
	return st.PutSetting(ctx, key, v)
}

// NoteTold keeps which signals supervision message id told conversation sid.
func (c *Component) NoteTold(ctx context.Context, sid, id string, at time.Time, signals map[string]json.RawMessage) {
	if err := editSetting(ctx, c, toldKey+sid, func(told *[]toldMessage) bool {
		*told = slices.DeleteFunc(*told, func(m toldMessage) bool { return m.ID == id || time.Since(m.At) > rewindForget })
		*told = append(*told, toldMessage{ID: id, At: at, Signals: signals})
		*told = (*told)[max(0, len(*told)-toldMax):]
		return true
	}); err != nil {
		c.host.Logf("what supervision told %s: %v", textfmt.Short(sid), err)
	}
}

// relayedID is the relay id of a message Persona put into the conversation, "" for any other item.
func relayedID(it proto.Item) string {
	if it.Role != "user" || it.Kind != proto.KindText {
		return ""
	}
	return prompts.RelayMessageID(it.Text)
}

// noteRewind writes down which relayed messages are among items, before a rewind of conversation sid.
func (c *Component) noteRewind(ctx context.Context, machine, sid string, items []proto.Item) error {
	var found []relayedMessage
	for _, it := range items {
		id, src := relayedID(it), prompts.ItemSource(it)
		if id == "" || src == nil || src.Kind != proto.SourceSupervision && (src.Kind != proto.SourceConversation || src.ConversationID == "") {
			continue
		}
		m := relayedMessage{ID: id, At: it.TS}
		if src.Kind == proto.SourceConversation {
			m.From = src.ConversationID
		}
		found = append(found, m)
	}
	if len(found) == 0 || c.rewound.raise == nil {
		return nil
	}
	return editSetting(ctx, c, rewindsKey, func(all *map[string]unsettledRewind) bool {
		if *all == nil {
			*all = map[string]unsettledRewind{}
		}
		r := (*all)[sid]
		r.Machine, r.Asked = machine, time.Now().UTC()
		for _, m := range found {
			if !slices.ContainsFunc(r.Messages, func(x relayedMessage) bool { return x.ID == m.ID }) {
				r.Messages = append(r.Messages, m)
			}
		}
		(*all)[sid] = r
		return true
	})
}

// SettleRewinds raises and tells what the rewinds asked for so far took out. The supervision watch calls it again and again.
func (c *Component) SettleRewinds(ctx context.Context) {
	st := c.host.Store()
	if st == nil || c.rewound.raise == nil {
		return
	}
	var all map[string]unsettledRewind
	if _, err := st.Setting(ctx, rewindsKey, &all); err != nil {
		c.host.Logf("rewinds to settle: %v", err)
		return
	}
	for sid, r := range all {
		if time.Since(r.Asked) < rewindSoon {
			continue
		}
		settled, err := c.settleRewind(ctx, sid, r)
		if err != nil && !errors.Is(err, errRewoundUnread) { // the computer may be off for days
			c.host.Logf("what a rewind of %s took out: %v", textfmt.Short(sid), err)
		}
		over := time.Since(r.Asked) > rewindForget
		if !over && !slices.Contains(slices.Collect(maps.Values(settled)), true) {
			continue
		}
		if err := editSetting(ctx, c, rewindsKey, func(all *map[string]unsettledRewind) bool {
			now := (*all)[sid] // another rewind may have been asked for since
			now.Messages = slices.DeleteFunc(now.Messages, func(m relayedMessage) bool { return over || settled[m.ID] })
			if len(now.Messages) == 0 {
				delete(*all, sid)
			} else {
				(*all)[sid] = now
			}
			return true
		}); err != nil {
			c.host.Logf("rewind of %s settled: %v", textfmt.Short(sid), err)
		}
	}
}

// settleRewind returns the messages of r there is nothing more to do for: the ones that went, once that is told, and the ones that are
// still there when no rewind can take them out any more.
func (c *Component) settleRewind(ctx context.Context, sid string, r unsettledRewind) (settled map[string]bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, settleBranchTimeout)
	defer cancel()
	settled = map[string]bool{}
	gone, err := c.goneMessages(ctx, sid, r)
	if err != nil {
		return nil, err
	}
	c.rewound.digests.Lock()
	defer c.rewound.digests.Unlock()
	var told []toldMessage
	if _, err := c.host.Store().Setting(ctx, toldKey+sid, &told); err != nil {
		return nil, err
	}
	latest := map[string]string{} // the message that told a signal last, by slot
	for _, m := range told {
		for slot := range m.Signals {
			latest[slot] = m.ID
		}
	}
	for _, m := range r.Messages {
		if !gone[m.ID] {
			settled[m.ID] = time.Since(r.Asked) > rewindSettles
			continue
		}
		if m.From != "" {
			settled[m.ID] = c.rewound.tell(ctx, m.From, sid, m.ID, m.At)
			continue
		}
		settled[m.ID] = true
		if i := slices.IndexFunc(told, func(t toldMessage) bool { return t.ID == m.ID }); i >= 0 {
			for slot, signal := range told[i].Signals {
				if latest[slot] == m.ID && !c.rewound.raise(ctx, sid, signal, told[i].At) {
					settled[m.ID] = false
				}
			}
		}
	}
	return settled, nil
}

// goneMessages says which messages of r conversation sid does not have any more, and will not get again either: one the computer holds
// to send it once more is not gone.
func (c *Component) goneMessages(ctx context.Context, sid string, r unsettledRewind) (map[string]bool, error) {
	machine, session := r.Machine, sid
	var conv *db.LogicalConversation
	if st, ok := c.host.Store().(ports.LogicalConversationStore); ok {
		var err error
		if conv, err = c.host.LogicalConversation(ctx, st, machine, sid); err != nil {
			return nil, err
		}
		if conv != nil && conv.Deleted {
			return nil, nil
		} else if conv != nil {
			machine = conv.MachineID
			if active, ok := conv.Active(); ok {
				session = active.SessionID
			}
		}
	}
	there := map[string]bool{} // read before the transcript: one that goes in meanwhile is in one of them
	if st, ok := c.host.Store().(interface {
		NodeSessionStop(ctx context.Context, machine, id string) (db.NodeSession, bool, error)
	}); ok {
		row, _, err := st.NodeSessionStop(ctx, machine, session)
		if err != nil {
			return nil, err
		}
		var held []assistantwire.RewindHeld
		if len(row.RewindHeld) > 0 {
			if err := json.Unmarshal(row.RewindHeld, &held); err != nil {
				return nil, err
			}
		}
		for _, h := range held {
			there[string(h.OnceID)] = true
		}
	}
	oldest := slices.MinFunc(r.Messages, func(a, b relayedMessage) int { return a.At.Compare(b.At) }).At
	partial := false
	items, _, whole := c.readBack(ctx, machine, sid, conv, func(items []proto.Item, lacks bool) bool {
		partial = partial || lacks
		return len(items) > 0 && !items[0].TS.IsZero() && items[0].TS.Before(oldest)
	})
	if partial || !whole && (len(items) == 0 || !items[0].TS.Before(oldest)) {
		return nil, errRewoundUnread
	}
	for _, it := range items {
		there[relayedID(it)] = true
	}
	gone := map[string]bool{}
	for _, m := range r.Messages {
		gone[m.ID] = !there[m.ID]
	}
	return gone, nil
}
