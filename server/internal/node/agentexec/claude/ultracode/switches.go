// Package ultracode owns Claude Code's ultracode switch in the sessions of this computer: what was last seen of it in
// each claude process, the switch that waits for a turn to end, and the command that makes it.
//
//persona:layer application
package ultracode

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Look is what one look at the sessions knows of them: a pass of the session list, or a look of its own.
type Look interface {
	IsAssistant(id string) bool
	// Evidence is what the session's transcript says of the claude that writes it.
	Evidence(id string) Evidence
}

// Sessions is what the node knows of a session, its line for the input, and the list it shows of them all.
type Sessions interface {
	Look
	// Agent is the session's live agent, its status corrected by what its transcript and hooks say.
	Agent(id string) (host.Agent, bool)
	// IsGuest waits for the stored session state, which knows a guest's conversation.
	IsGuest(ctx context.Context, id string) (bool, error)
	// InputTurn waits for the session's turn at the input, in line with its messages.
	InputTurn(ctx context.Context, id string) (func(), error)
	// Pane is where the session runs, or the refusal for one that runs in no pane.
	Pane(ctx context.Context, id string) (string, error)
	// Notify sends the session list to the manager: asked as the answer to a request, else only when it changed.
	Notify(asked bool)
}

// Terminal is the pane the command is typed in.
type Terminal interface {
	// DrivesScreen: the pane's host reads its screen back and types on it.
	DrivesScreen(pane string) bool
	// CheckBox refuses when a draft or a dialog is in the way.
	CheckBox(ctx context.Context, pane string) error
	ReadPane(ctx context.Context, pane string) (string, error)
	// Type submits text. refused is the refusal for an err that typed nothing, nil for one that may have.
	Type(ctx context.Context, pane, text string) (refused, err error)
}

// Computer is what a start and a read of a whole transcript ask of the computer.
type Computer interface {
	// StartsIn is the version of the claude a new session runs, asked for only when the host it starts in drives screens
	// (Terminal.DrivesScreen).
	StartsIn(ctx context.Context) (version string, onScreen bool)
	// TakeBigRead waits for the one read of a big transcript the computer does at a time.
	TakeBigRead() (done func())
}

// Book holds what is known of the switch in each session of one connection. The zero Book is ready to use. Its lock is
// a leaf: only the session records are read while it is held.
type Book struct {
	mu       sync.Mutex
	sessions map[string]*state
}

// Forget drops what is known of session id: its conversation was cleared or never came to be.
func (b *Book) Forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sessions, id)
}

// Known: a claude process of session id was seen here, or its switch was asked about.
func (b *Book) Known(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessions[id] != nil
}

// Switches acts on the sessions in a Book.
type Switches struct {
	book     *Book
	records  *record.Store
	node     Sessions
	terminal Terminal
	computer Computer
}

// New is the switches of book. records is where the observations of Persona's own sessions are kept.
func New(book *Book, records *record.Store, node Sessions, terminal Terminal, computer Computer) Switches {
	return Switches{book: book, records: records, node: node, terminal: terminal, computer: computer}
}

// Wanted: a start asks for ultracode on. false asks for nothing a new process does not do anyway, and is taken as if it
// was left out: no agent or version check, no command.
func Wanted(on *bool) bool { return on != nil && *on }

// StartsProcess: the hook is the first of a new claude process of its session's own. resent: the hook's program asks
// again after it lost its connection.
func StartsProcess(in hookwire.Input, resent bool) bool {
	return !resent && in.AgentID == "" && in.HookEventName == "SessionStart" &&
		(in.Source == "startup" || in.Source == "resume") && nodeclient.ValidSessionID(string(in.SessionID))
}

// Hooked takes the process boundary a hook tells of (StartsProcess).
func (s Switches) Hooked(in hookwire.Input) {
	id := string(in.SessionID)
	if s.node.IsAssistant(id) {
		return
	}
	s.Begin(id, in.Source == "resume", 0, time.Now())
}

// Begin invalidates every older observation: a new claude process of the session started. hookWait, above 0:
// started here, and its first hook, when it comes within hookWait, completes its boundary without dropping its start
// choice.
func (s Switches) Begin(id string, resume bool, hookWait time.Duration, now time.Time) {
	own := hookWait > 0
	seen := s.node.Evidence(id)
	s.book.mu.Lock()
	u := s.locked(id)
	u.observe(seen)
	if !own && u.awaitingHook && resume == u.awaitingResume && time.Since(u.Since) < u.hookWait {
		u.awaitingHook = false
		// Keep the launch boundary: the hook may reach node after a slash verdict.
		s.book.mu.Unlock()
		return
	}
	lost := u.LostAt
	previousSince, previousAt := u.Since, u.At
	if u.Value != nil && *u.Value {
		lost = &recordwire.UltracodeLoss{Time: now.UTC()}
	}
	u.Ultracode = recordwire.Ultracode{Since: now.UTC(), LostAt: lost}
	if resume {
		u.Value, u.At = new(recordwire.UltracodeSwitch(false)), now.UTC()
	}
	u.pending, u.note, u.rejectedModel = nil, "", ""
	u.applying = false
	u.failures, u.retryAt = 0, time.Time{}
	u.awaitingHook, u.awaitingResume, u.hookWait = own, resume, hookWait
	s.book.mu.Unlock()
	s.persist(id)
	if resume && seen.reading && lost == nil {
		s.recoverLost(id, seen.path, previousSince, previousAt, now.UTC())
	}
}

// Since is when session id's claude process started as far as the node saw it (its process boundary: a start or resume
// of Persona's, a SessionStart hook), zero when it did not.
func (s Switches) Since(id string) time.Time {
	s.book.mu.Lock()
	var since time.Time
	if u := s.book.sessions[id]; u != nil {
		since = u.Since
	}
	s.book.mu.Unlock()
	if since.IsZero() {
		if rec, ok := s.records.Ultracode(id); ok {
			since = rec.Since
		}
	}
	return since
}

// Row fills a Claude row's ultracode fields and runs a queued switch once its turn is over. Only a running row reads
// its transcript: an offline one shows what was last seen of its process, and no version of the past.
func (s Switches) Row(row *proto.Session, look Look) {
	if row.Agent != "claude" {
		return
	}
	running := row.PaneID != "" && row.Status != proto.StatusOffline
	if !running && row.Ultracode == nil && row.UltracodeNote == "" && !row.UltracodePending && row.UltracodeLostAt == nil {
		// An offline row with no in-memory or stored ultracode state leaves all fields zero and triggers no work.
		// Check this before IsAssistant so offline Claude sessions do not stat transcript paths every list pass.
		s.book.mu.Lock()
		u := s.book.sessions[row.SessionID]
		hasMem := u != nil && (u.Ultracode != (recordwire.Ultracode{}) || u.note != "" || u.pending != nil || u.dirty)
		s.book.mu.Unlock()
		if !hasMem {
			if s.records == nil || s.records.IsLoading() {
				return
			}
			if _, stored := s.records.Ultracode(row.SessionID); !stored {
				return
			}
		}
	}
	if look.IsAssistant(row.SessionID) {
		return
	}
	var seen Evidence
	if running {
		seen = look.Evidence(row.SessionID)
	}
	if row.Model != "" {
		seen.model = row.Model
	}
	s.book.mu.Lock()
	u := s.locked(row.SessionID)
	if !u.hydrated { // the state is still loading: which process the evidence belongs to is not known yet
		row.UltracodePending = u.pending != nil
		s.book.mu.Unlock()
		return
	}
	before := u.Ultracode
	if running {
		u.observe(seen)
	}
	changed := before != u.Ultracode
	row.Ultracode, row.UltracodeNote, row.UltracodePending, row.UltracodeLostAt = (*bool)(u.Value), u.note, u.pending != nil, nil
	if u.LostAt != nil {
		row.UltracodeLostAt = &u.LostAt.Time
	}
	if running {
		if note := u.versionNote(seen); note != "" {
			row.UltracodeNote = note
		}
	}
	run := running && u.pending != nil && !u.applying && !row.Starting &&
		(row.Status == proto.StatusIdle || row.Status == proto.StatusDone) && time.Now().After(u.retryAt)
	if run {
		u.applying = true
	}
	s.book.mu.Unlock()
	if changed {
		s.persist(row.SessionID)
	}
	if run {
		go s.retry(row.SessionID, row.PaneID)
	}
}

// StateLoaded ends loading the session state (record.Store.IsLoading): every session's stored observation is read in,
// and what was seen meanwhile of Persona's own sessions is written.
func (s Switches) StateLoaded() {
	s.records.EndLoad()
	var dirty []string
	s.book.mu.Lock()
	for id := range s.book.sessions {
		if s.locked(id).dirty {
			dirty = append(dirty, id)
		}
	}
	s.book.mu.Unlock()
	for _, id := range dirty {
		s.persist(id)
	}
}

// StateReloaded: the session state came on a later try after the first one failed and ended the loading, so every
// session's state was read in against an empty one (no stored observation). It is read in again, by the same rule as at
// a first load (locked): a stored observation wins over what was seen meanwhile without a process boundary of its own,
// which otherwise the next write would put over it (its Since, LostAt and LostDismissed lost). What stands is written.
func (s Switches) StateReloaded() {
	s.book.mu.Lock()
	for _, u := range s.book.sessions {
		u.hydrated = false
	}
	s.book.mu.Unlock()
	s.StateLoaded()
}
