package askround

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The ask-todo book: the durable records of the ask_user questions whose cards nobody answered, now to-dos (#1617).
// This file owns the record, the book and its persistence; the root keeps the orchestration (making the to-do, telling
// the asking conversation, claiming and settling its answer, the deadline sweep's effects) and reaches the book through
// Lock/List.

const (
	// Key is the settings key the records are kept under.
	Key = "assistant.ask_todos"
	// Keep is how long a question's record is kept after it was asked; a to-do still open after it is an ordinary
	// to-do from then on (its decision goes to no conversation).
	Keep = 30 * 24 * time.Hour
	// Max bounds the records; past it the oldest go first.
	Max = 200
	// Prefix is the prefix of every to-do a question became; the lifecycle package owns the same convention.
	Prefix = "todo_ask_"
)

// ClaimHold is how long a claimed answer holds off another before it counts as lost: longer than a send takes. A
// variable for the tests.
var ClaimHold = 5 * time.Minute

// AskTodo is the record of a question that became a to-do.
type AskTodo struct {
	TodoID      string `json:"todo_id"`
	Interaction string `json:"interaction_id"`
	MachineID   string `json:"machine_id"`
	SessionID   string `json:"session_id"`
	// Questions are the questions as asked.
	Questions       []string         `json:"questions"`
	QuestionDetails []proto.Question `json:"question_details,omitempty"`
	AskedAt         time.Time        `json:"asked_at"`
	// ClaimedAt is when the owner's call was claimed for the conversation and is being sent; AnsweredAt when it went,
	// DroppedAt when closing the to-do without one was told: each is told once. Zero until then.
	ClaimedAt  time.Time   `json:"claimed_at,omitzero"`
	ClaimedRun *db.TodoRun `json:"claimed_run,omitempty"`
	AnsweredAt time.Time   `json:"answered_at,omitzero"`
	DroppedAt  time.Time   `json:"dropped_at,omitzero"`
	// Deadline, Reversible and Recommends are the question's deadline, whether it can be undone, and each question's
	// recommended option (#3127).
	Deadline   time.Time `json:"deadline,omitzero"`
	Reversible bool      `json:"reversible,omitempty"`
	Recommends []string  `json:"recommends,omitempty"`
	DueAt      time.Time `json:"due_at,omitzero"`
	// ByDefault reserves recommendation delivery, including recovery after a lost claim.
	ByDefault bool `json:"by_default,omitempty"`
	// CardSource preserves the originating ask_user card's ledger source.
	CardSource string `json:"card_source,omitempty"`
}

// Held: an answer of a's is being sent.
func (a AskTodo) Held(now time.Time) bool {
	return !a.ClaimedAt.IsZero() && now.Sub(a.ClaimedAt) < ClaimHold
}

// Book is the durable book of question to-dos. Its mu guards list; the root holds it as the Service's askTodos field
// and keeps taking the lock through Lock/Unlock so the existing lock order (todos.writing → askTodos.mu → relays.mu)
// is unchanged.
type AskTodoBook struct {
	mu     sync.Mutex
	loaded bool
	list   []AskTodo
	// Making is held while a question's to-do is made, so two hand-overs of one expiry make one.
	Making sync.Mutex
}

// Lock, Unlock and the list accessors let the root's orchestration keep taking the book's lock as it did when the
// struct lived there.
func (b *AskTodoBook) Lock()   { b.mu.Lock() }
func (b *AskTodoBook) Unlock() { b.mu.Unlock() }

// TryLock is TryLock of the book's lock: for the tests that hold a claim and check a run is read without it.
func (b *AskTodoBook) TryLock() bool { return b.mu.TryLock() }

// List is the book's records; the caller holds the lock.
func (b *AskTodoBook) List() []AskTodo { return b.list }

// SetList replaces the book's records; the caller holds the lock.
func (b *AskTodoBook) SetList(list []AskTodo) { b.list = list }

// Loaded says whether the records were read; the caller holds the lock.
func (b *AskTodoBook) Loaded() bool { return b.loaded }

// SetLoaded marks the records read (or failed to read); the caller holds the lock.
func (b *AskTodoBook) SetLoaded(loaded bool) { b.loaded = loaded }

// ID is the to-do id of interaction ix: Prefix + the interaction id without its "ix_".
func ID(ix proto.Interaction) string { return Prefix + strings.TrimPrefix(ix.ID, "ix_") }

// IsAskTodo: id is a to-do that came from a question.
func IsAskTodo(id string) bool { return len(id) >= len(Prefix) && id[:len(Prefix)] == Prefix }

// Load reads the records once; the caller holds the lock. false when the store could not be read (they stay unloaded,
// and the next call tries again). A book with no store is loaded empty.
func LoadAskTodos(ctx context.Context, h Host, b *AskTodoBook) bool {
	if b.loaded {
		return true
	}
	var list []AskTodo
	if st := h.Store(); st != nil {
		if _, err := st.Setting(ctx, Key, &list); err != nil {
			h.Logf("ask_user to-dos: load: %v", err)
			return false
		}
	}
	b.list, b.loaded = list, true
	return true
}

// Save writes the records, the ones past Keep (and past Max) dropped first; the caller holds the lock.
func SaveAskTodos(ctx context.Context, h Host, b *AskTodoBook) error {
	now := time.Now()
	b.list = slices.DeleteFunc(b.list, func(a AskTodo) bool { return now.Sub(a.AskedAt) > Keep })
	if n := len(b.list) - Max; n > 0 {
		slices.SortStableFunc(b.list, func(x, y AskTodo) int { return x.AskedAt.Compare(y.AskedAt) })
		b.list = slices.Delete(b.list, 0, n)
	}
	st := h.Store()
	if st == nil {
		return nil
	}
	list := b.list
	if list == nil {
		list = []AskTodo{}
	}
	return st.PutSetting(ctx, Key, list)
}

// Index is the position of to-do id's record in the book, -1 when it has none; the caller holds the lock.
func IndexAskTodo(b *AskTodoBook, id string) int {
	return slices.IndexFunc(b.list, func(a AskTodo) bool { return a.TodoID == id })
}

// Find returns the record of to-do id; the caller holds the lock.
func FindAskTodo(b *AskTodoBook, id string) (AskTodo, bool) {
	i := IndexAskTodo(b, id)
	if i < 0 {
		return AskTodo{}, false
	}
	return b.list[i], true
}
