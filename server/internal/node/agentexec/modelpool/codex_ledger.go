package modelpool

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
)

// CodexLedger serializes Codex picks with the other settings in the same
// ledger. The driver cannot acquire the shared lock or change other rows.
type CodexLedger struct {
	mu   sync.Locker
	rows *Settings
}

func (s *Settings) CodexLedger(mu sync.Locker) CodexLedger { return CodexLedger{mu, s} }

func (l CodexLedger) CodexPending(id string) *codex.Pending {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rows.CodexPending(id)
}

func (l CodexLedger) CodexFor(id, conn, thread string, snapshot *codex.Pending) *codex.Pending {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rows.CodexFor(id, conn, thread, snapshot)
}

func (l CodexLedger) SetCodex(id string, p *codex.Pending) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows.SetCodex(id, p)
}

func (l CodexLedger) MergeCodex(id, conn, thread string, change codex.ModelChange, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows.MergeCodex(id, conn, thread, change, at)
}

func (l CodexLedger) DropCodexIf(id, conn, thread string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rows.DropCodexIf(id, conn, thread)
}

func (l CodexLedger) TakeCodex(id, conn, thread, model, effort string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rows.TakeCodex(id, conn, thread, model, effort)
}

func (l CodexLedger) Desktop(id string) DesktopPick {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, _ := l.rows.Desktop(id)
	return p
}
func (l CodexLedger) PickDesktop(id, model, effort string, takesNone, cleared bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows.PickDesktop(id, model, effort, takesNone, cleared, now)
}

func (l CodexLedger) NoteModel(id, model, from string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows.SetModelPick(id, &modelswitch.PendingModel{Model: model, From: from, At: time.Now()})
}
