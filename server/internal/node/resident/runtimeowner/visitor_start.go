package runtimeowner

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// Visit retains the original runtime and session identity throughout one start.
type Visit struct {
	rows    *record.Store
	dir     *Directory
	before  map[string]bool
	runtime string
	id      string
	start   recordwire.VisitorStart
}

// StartVisitor records the process before reserving the session and contacting
// the companion. The caller never needs access to the process table.
func (b *Directory) StartVisitor(ctx context.Context, rows *record.Store, h *Conn, before map[string]bool, id string, flags guest.Visitors, start recordwire.VisitorStart) (*Visit, error) {
	if nodekit.VisitorRuntime(ctx) == "" {
		return nil, nil
	}
	runtime := h.ID()
	known := flags.Visitor(id)
	if nodekit.VisitorElsewhere(ctx, runtime) || !known && before[id] {
		return nil, nodekit.ErrVisitorMismatch
	}
	if !b.registerVisitor(h, id) {
		return nil, nodekit.ErrVisitorSystem
	}
	start.Engine = EngineRuntime(runtime)
	start.Process = b.RunsIn(id, "")
	start.Began = time.Now().UTC()
	if !known {
		if err := guest.ClaimVisitor(rows, id, before, start, ValidID(id)); err != nil {
			b.visitorNotStarted(id)
			return nil, err
		}
	}
	rows.NoteVisitorProcesses(b.RunsIn)
	return &Visit{rows: rows, dir: b, before: before, runtime: runtime, id: id, start: start}, nil
}

// registerVisitor records that a visitor's session is asked of h now; false when it is not known where it would run.
func (b *Directory) registerVisitor(h *Conn, id string) bool {
	if b == nil || h == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && !h.hello.Caps.RemoteAgent && b.processes.Start(h.proc, id)
}

func (b *Directory) visitorNotStarted(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	b.processes.NotStarted(id)
	b.mu.Unlock()
}

// NeedsSnapshot limits the second lookup to an unexpected, unclaimed identity.
func (v *Visit) NeedsSnapshot(answer string, err error) bool {
	return v != nil && err == nil && answer != v.id && answer != "" && !v.before[answer] && !v.dir.underWay.MayBe(v.runtime, answer)
}

// Answer never transfers an existing owner's session to a visitor. Only
// an unclaimed session that this start created may be interrupted.
func (v *Visit) Answer(answer string, err error, now map[string]bool, stop func(string) bool) error {
	if v == nil {
		return err
	}
	b := v.dir
	if err == nil && answer != v.id {
		theirs := guest.ClaimVisitor(v.rows, answer, now, v.start, ValidID(answer)) == nil
		stray := answer
		if v.before[answer] {
			stray = ""
		}
		b.mu.Lock()
		b.processes.Astray(v.id, stray, theirs)
		b.mu.Unlock()
		if theirs && stop(answer) {
			b.mu.Lock()
			b.processes.Stopped(v.id)
			b.mu.Unlock()
		}
		err = nodekit.ErrVisitorMismatch
	} else if runtimeextras.StartRefused(err) {
		b.visitorNotStarted(v.id)
	}
	v.rows.NoteVisitorProcesses(b.RunsIn)
	return err
}
