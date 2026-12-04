package assistant

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/db"
)

// Hand-off latency (#22427, #22428; docs/assistant/assistant.md "Hand-off latency"): how long work handed to a
// conversation waits for that conversation's first action on it, per day and kind. A hand-off is one of
//
//   - "return" and "decision": a supervision signal of that custody class (supervise_custody_class.go), from when it
//     arose to the delivery of the supervision message that carries it;
//   - "send": a waking conversation_send, from when it was sent to its delivery;
//   - "kept": a message conversation_send kept without waking its receiver (relay_look_by.go), from when it was sent
//     to the delivery of the message it went in with.
//
// The first action is that delivery: the receiver's next turn starts with it. Each taken hand-off is a work event
// (handoffTakenEvent) carrying only its kind and when it was handed off; a kept message that left unread is one too
// (handoffDroppedEvent). What still waits is read from the running manager's own queues. Nothing records or returns
// any words, title, task or conversation: the read is counts and seconds, so a read-only device may have it.
//
// GET /api/v1/assistant/handoff-latency?days=14&tz=<IANA zone> answers one row per day and kind that has anything,
// newest day first: the hand-offs taken (samples) and their median, P90 and longest wait in seconds, the ones still
// pending, and the kept messages that left unread (dropped).
const (
	handoffTakenEvent   = "handoff_taken"
	handoffDroppedEvent = "handoff_dropped"

	handoffReturn   = "return"
	handoffDecision = "decision"
	handoffSend     = "send"
	handoffKept     = "kept"

	// handoffDaysDefault and handoffDaysMax bound the read: work events are kept 30 days.
	handoffDaysDefault = 14
	handoffDaysMax     = 30
)

// handoffKinds is the order a day's rows go in.
var handoffKinds = []string{handoffReturn, handoffDecision, handoffSend, handoffKept}

// handoffTaken records that a hand-off of kind, made at handed, reached conversation to now.
func (s *Service) handoffTaken(to, kind string, handed time.Time) {
	if handed.IsZero() {
		return
	}
	s.workEvent("", to, handoffTakenEvent, map[string]any{"kind": kind, "handed_at": handed.UTC().Format(time.RFC3339Nano)})
}

// handoffDropped records that a hand-off of kind, made at handed, left conversation to unread.
func (s *Service) handoffDropped(to, kind string, handed time.Time) {
	if handed.IsZero() {
		return
	}
	s.workEvent("", to, handoffDroppedEvent, map[string]any{"kind": kind, "handed_at": handed.UTC().Format(time.RFC3339Nano)})
}

// handoffDelivered records the hand-offs a message delivered into conversation to carried: the supervision signals
// that return work or wait on a decision, or the conversation_send itself.
func (s *Service) handoffDelivered(to string, msg relayMsg) {
	switch {
	case msg.Tool == superviseTool:
		signals, ok := decodeDigestSignals(msg.Signals)
		if !ok {
			return
		}
		for _, g := range signals {
			if g.immediate() {
				s.handoffTaken(to, g.handoffKind(), g.At)
			}
		}
	case msg.Tool == "conversation_send" && msg.From != "":
		s.handoffTaken(to, handoffSend, msg.At)
	}
}

// handoffKind is the hand-off kind of an immediate signal: "return" for its Return class, else "decision".
func (g superviseSignal) handoffKind() string {
	if g.custodyClass() == custody.ClassReturn() {
		return handoffReturn
	}
	return handoffDecision
}

// handoffPending is one hand-off still waiting: its kind and when it was handed off.
type handoffPending struct {
	kind string
	at   time.Time
}

// handoffsPending reads what still waits in the running manager: the gathered supervision signals that return work or
// wait on a decision, the queued waking conversation_sends, and the kept ones.
func (s *Service) handoffsPending(ctx context.Context) []handoffPending {
	var out []handoffPending
	b := &s.supervise
	b.mu.Lock()
	for _, g := range b.pending {
		if g.Kind != "" && g.immediate() {
			out = append(out, handoffPending{kind: g.handoffKind(), at: g.At})
		}
	}
	b.mu.Unlock()
	r := &s.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	if !s.relayLocked(ctx) {
		return out
	}
	for _, q := range r.st.Queue {
		for _, m := range q {
			if m.Tool == "conversation_send" && m.From != "" {
				out = append(out, handoffPending{kind: handoffSend, at: m.At})
			}
		}
	}
	for _, q := range r.st.Later {
		for _, m := range q {
			if m.keptSend() {
				out = append(out, handoffPending{kind: handoffKept, at: m.At})
			}
		}
	}
	return out
}

// handoffLatency is GET /api/v1/assistant/handoff-latency's answer.
type handoffLatency struct {
	Days int              `json:"days"`
	Zone string           `json:"zone"`
	Rows []handoffDayKind `json:"rows"`
}

// handoffDayKind is one day's hand-offs of one kind.
type handoffDayKind struct {
	Date          string `json:"date"` // YYYY-MM-DD in Zone
	Kind          string `json:"kind"`
	Samples       int    `json:"samples"`
	MedianSeconds int64  `json:"median_seconds"`
	P90Seconds    int64  `json:"p90_seconds"`
	MaxSeconds    int64  `json:"max_seconds"`
	Pending       int    `json:"pending"`
	Dropped       int    `json:"dropped"`
}

// summarizeHandoffs buckets events (handoffTakenEvent and handoffDroppedEvent) and pending by the day, in loc, they
// were handed off, from the start of since's day through now. Events of other kinds, of an unknown hand-off kind, or
// without a readable hand-off time are left out. Rows go newest day first, then in handoffKinds' order; an empty
// window answers no rows.
func summarizeHandoffs(days int, since, now time.Time, loc *time.Location, events []db.WorkEvent, pending []handoffPending) handoffLatency {
	out := handoffLatency{Days: days, Zone: loc.String(), Rows: []handoffDayKind{}}
	start := since.In(loc)
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
	type bucket struct {
		waits            []int64
		pending, dropped int
	}
	buckets := map[[2]string]*bucket{}
	at := func(handed time.Time, kind string) *bucket {
		if handed.Before(start) || handed.After(now) || !slices.Contains(handoffKinds, kind) {
			return nil
		}
		k := [2]string{handed.In(loc).Format(time.DateOnly), kind}
		if buckets[k] == nil {
			buckets[k] = &bucket{}
		}
		return buckets[k]
	}
	for _, e := range events {
		if e.Kind != handoffTakenEvent && e.Kind != handoffDroppedEvent {
			continue
		}
		kind, _ := e.Detail["kind"].(string)
		raw, _ := e.Detail["handed_at"].(string)
		handed, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			continue
		}
		b := at(handed, kind)
		if b == nil {
			continue
		}
		switch e.Kind {
		case handoffTakenEvent:
			b.waits = append(b.waits, int64(math.Round(max(0, e.At.Sub(handed).Seconds()))))
		case handoffDroppedEvent:
			b.dropped++
		}
	}
	for _, p := range pending {
		if b := at(p.at, p.kind); b != nil {
			b.pending++
		}
	}
	for k, b := range buckets {
		row := handoffDayKind{Date: k[0], Kind: k[1], Samples: len(b.waits), Pending: b.pending, Dropped: b.dropped}
		if n := len(b.waits); n > 0 {
			slices.Sort(b.waits)
			row.MedianSeconds = b.waits[nearestRank(n, 0.5)]
			row.P90Seconds = b.waits[nearestRank(n, 0.9)]
			row.MaxSeconds = b.waits[n-1]
		}
		out.Rows = append(out.Rows, row)
	}
	slices.SortFunc(out.Rows, func(a, b handoffDayKind) int {
		if c := cmp.Compare(b.Date, a.Date); c != 0 {
			return c
		}
		return cmp.Compare(slices.Index(handoffKinds, a.Kind), slices.Index(handoffKinds, b.Kind))
	})
	return out
}

// nearestRank is the index of the q quantile of n sorted values by the nearest-rank method.
func nearestRank(n int, q float64) int {
	return min(n-1, max(0, int(math.Ceil(q*float64(n)))-1))
}

// handoffEventStore is what the read needs of the work store.
type handoffEventStore interface {
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

// handoffEvents reads the hand-off events from since through now: from the database, or, with none (tests), from
// the events the manager remembered.
func (s *Service) handoffEvents(ctx context.Context, since, now time.Time) ([]db.WorkEvent, error) {
	kinds := []string{handoffTakenEvent, handoffDroppedEvent}
	if st, ok := s.workDB().(handoffEventStore); ok && st != nil {
		return st.WorkEventsBetween(ctx, since, now, kinds)
	}
	if s.workDB() != nil {
		return nil, errors.New("the work store cannot read events")
	}
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	var out []db.WorkEvent
	for _, e := range s.work.testEvents {
		if slices.Contains(kinds, e.Kind) && !e.At.Before(since) && !e.At.After(now) {
			out = append(out, e)
		}
	}
	return out, nil
}

// handoffReader: a full device, an extension relayed here, or a read-only session may read the counts.
func handoffReader(r *http.Request) bool {
	role := r.Header.Get(RoleHeader)
	return fullRole(r) || role == roleReadOnly
}

// roleReadOnly is the role the hub relays for a read-only verification session (hub/readonly_sessions.go).
const roleReadOnly = "readonly"

func (s *Service) handoffLatencyRoutes() {
	// ?days=14 (the default; at most 30, as long as the events are kept) &tz=<IANA zone> (default: the owner's).
	s.handle("GET /api/v1/assistant/handoff-latency", func(w http.ResponseWriter, r *http.Request) {
		if !handoffReader(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a full device or a read-only session reads the hand-off latency"))
			return
		}
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		if days <= 0 || days > handoffDaysMax {
			days = handoffDaysDefault
		}
		loc := s.location(r.Context())
		if tz := r.URL.Query().Get("tz"); tz != "" {
			l, err := time.LoadLocation(tz)
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, errors.New("tz is not a known time zone"))
				return
			}
			loc = l
		}
		now := time.Now().In(loc)
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		since := today.AddDate(0, 0, -(days - 1))
		events, err := s.handoffEvents(r.Context(), since, now)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, summarizeHandoffs(days, since, now, loc, events, s.handoffsPending(r.Context())))
	})
}
