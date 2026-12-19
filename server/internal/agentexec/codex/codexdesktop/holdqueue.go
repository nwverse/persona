// Package codexdesktop owns the node-free Codex Desktop / native-queue driver
// body: the per-thread hold state machine, typed app-server payloads, queue
// planning and projection, IPC framing, and the Desktop App state/effort
// projections. The node package wires this engine to its live Node through the
// Host port.
//
//persona:layer library
package codexdesktop

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Hold timing defaults. Tests lower the poll/grace values through the exported
// variables so the state machine stays deterministic and fast.
var (
	// HoldPoll is how often a waiting message looks whether its turn ended.
	HoldPoll = time.Second
	// HoldMax is how long a message waits for a turn to end before it is dropped.
	HoldMax = 12 * time.Hour
	// StartGrace is how long a turn the node started counts as running while the
	// App has written nothing of it.
	StartGrace = 20 * time.Second
)

// Source identifies one Codex App thread on one home directory. Path is the
// rollout file when known (empty for history-db-only chats).
type Source struct {
	Home   string
	Thread string
	Path   string
}

// Key is the map key for a source: home and thread are enough.
func (s Source) Key() string { return s.Home + "\x00" + s.Thread }

// Message is one outbound message held for a busy App thread.
type Message struct {
	OnceID   assistantwire.RelayOnceID
	Text     string
	Paths    []string // pictures saved on this computer
	ClientID string   // stable clientUserMessageId across held/native-queue fallback
	Lang     i18n.Lang
}

// Thread is the engine's side of one App thread: what waits for its turn to end
// and the last turn it started.
type Thread struct {
	Send      sync.Mutex // one decision and start at a time for the thread
	Src       Source
	Held      []Message
	Waiting   bool // a goroutine delivers Held once the turn ends
	StartedAt time.Time
	StartMark string
}

// RecentlyStartedAt is the pure timing predicate behind Thread.RecentlyStarted.
func RecentlyStartedAt(startedAt time.Time, startMark, mark string, now time.Time, grace time.Duration) bool {
	return !startedAt.IsZero() && now.Sub(startedAt) < grace && mark == startMark
}

// RecentlyStarted reports whether a turn the node started moments ago is still
// unobserved by the App (same turn mark inside StartGrace).
func (t *Thread) RecentlyStarted(mark string, now time.Time) bool {
	return RecentlyStartedAt(t.StartedAt, t.StartMark, mark, now, StartGrace)
}

// CoalesceAppend appends m unless it carries a non-empty OnceID already present
// in held. It returns the resulting slice and duplicated=true for a retry of the
// same relay delivery.
func CoalesceAppend(held []Message, m Message) (next []Message, duplicated bool) {
	if m.OnceID != "" {
		for _, h := range held {
			if h.OnceID == m.OnceID {
				return held, true
			}
		}
	}
	return append(held, m), false
}

// HasOnceID reports whether the held batch already contains onceID (coalescing
// a retried send of the same relay delivery).
func (t *Thread) HasOnceID(onceID assistantwire.RelayOnceID) bool {
	if onceID == "" {
		return false
	}
	for _, m := range t.Held {
		if m.OnceID == onceID {
			return true
		}
	}
	return false
}

// HoldQueue is the process-wide set of per-thread hold states.
type HoldQueue struct {
	mu sync.Mutex
	m  map[string]*Thread
}

// NewHoldQueue constructs an empty queue.
func NewHoldQueue() *HoldQueue { return &HoldQueue{} }

// ThreadFor returns the thread state for src, creating it on first use.
func (q *HoldQueue) ThreadFor(src Source) *Thread {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.m == nil {
		q.m = map[string]*Thread{}
	}
	t := q.m[src.Key()]
	if t == nil {
		t = &Thread{Src: src}
		q.m[src.Key()] = t
	}
	return t
}

// Reset drops every thread (tests and process teardown).
func (q *HoldQueue) Reset() {
	q.mu.Lock()
	q.m = map[string]*Thread{}
	q.mu.Unlock()
}

// TurnInput is one typed element of a Codex app-server turn input slice.
type TurnInput interface{ turnInput() }

// TurnTextInput is a text element carrying the empty text_elements array the
// App server expects for a plain turn.
type TurnTextInput struct {
	Type         string `json:"type"`
	Text         string `json:"text"`
	TextElements []any  `json:"text_elements"`
}

func (TurnTextInput) turnInput() {}

// TurnImageInput is a local image element referenced by its saved path.
type TurnImageInput struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

func (TurnImageInput) turnInput() {}

// TurnInputs builds the ordered typed input for a batch of held messages: all
// texts joined into one text element, then every attached image in order.
func TurnInputs(msgs []Message) []TurnInput {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.Text != "" {
			texts = append(texts, m.Text)
		}
		paths = append(paths, m.Paths...)
	}
	input := make([]TurnInput, 0, len(texts)+len(paths))
	if len(texts) > 0 {
		input = append(input, TurnTextInput{
			Type:         "text",
			Text:         joinTexts(texts),
			TextElements: []any{},
		})
	}
	for _, p := range paths {
		input = append(input, TurnImageInput{Type: "localImage", Path: p})
	}
	return input
}

func joinTexts(texts []string) string {
	out := ""
	for i, t := range texts {
		if i > 0 {
			out += "\n\n"
		}
		out += t
	}
	return out
}
