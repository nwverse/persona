package hooks

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// An allow that Claude Code does not take (#3752). Claude Code 2.1.322 runs the PermissionRequest hooks for its own
// safety checks ("Dangerous rm operation …", asked even in bypass mode, with "Claude Code will automatically block this
// request in 1:59"), so Persona's hook makes a permission card, but it ignores an allow for them; a deny it takes. The
// card was over, herdr still called the agent working, and the dialog held the terminal with nothing on the phone to
// answer it: every message to the agent was refused as dialog_open. So once the node hands a hook an allow, it reads
// the pane a moment later. A dialog still there lists the session as blocked, the dialog's first line its reason,
// whatever herdr says, and the manager's screen card (Claude's own dialog, its warning and countdown, answered with
// keys) takes it from there. The pane is read again while the dialog stays, until it is gone or the watch expires.

// DialogPane supplies a terminal observation and an invalidation when its status changes.
type DialogPane interface {
	DialogScreen(context.Context, string) (string, error)
	DialogChanged()
}

type followTiming struct{ settle, every, lifetime time.Duration }

// NewDialogs sets the observation intervals for this session list. The zero
// value of Dialogs uses Claude's normal response and countdown intervals.
func NewDialogs(settle, every, lifetime time.Duration) Dialogs {
	return Dialogs{timing: &followTiming{settle, every, lifetime}}
}

const allowReadErrorLimit = 3

type allowWatch struct {
	pane string
	gen  int64
	head string // the first line of the dialog that holds the terminal, "" while none is known
}

// Dialogs are the sessions whose panes are followed after an allow, by session id.
type Dialogs struct {
	timing *followTiming
	mu     sync.Mutex
	gen    int64
	m      map[string]*allowWatch
}

// WatchAllow follows the pane of a session whose hook was just handed an allow. A newer allow for the session takes
// over from the one before.
func (w *Dialogs) WatchAllow(session, pane string, source DialogPane, logger *log.Logger) {
	if session == "" || pane == "" {
		return
	}

	gen := w.BeginDialog(session, pane)
	go w.followAllow(session, pane, gen, source, logger)
}

func (w *Dialogs) followAllow(session, pane string, gen int64, source DialogPane, logger *log.Logger) {
	// Give Claude time to take the allow. Its own blocking prompt expires after two minutes.
	settle, every, lifetime := 1500*time.Millisecond, 3*time.Second, 3*time.Minute
	if t := w.timing; t != nil {
		settle, every, lifetime = t.settle, t.every, t.lifetime
	}
	ctx, stop := context.WithTimeout(context.Background(), lifetime)
	defer stop()
	wait := settle
	emptyReads, readErrors := 0, 0
	for {
		var found string
		var readErr error
		select {
		case <-ctx.Done():
		case <-time.After(wait):
			readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			text, err := source.DialogScreen(readCtx, pane)
			cancel()
			readErr = err
			if err == nil {
				found = screen.DialogHead(text)
			}
		}
		wait = every
		switch {
		case readErr != nil:
			readErrors++
			emptyReads = 0
		case found == "":
			emptyReads++
			readErrors = 0
		default:
			emptyReads, readErrors = 0, 0
		}
		var endReason string
		switch {
		case ctx.Err() != nil:
			endReason = "watch expired"
		case readErrors >= allowReadErrorLimit:
			endReason = "watch stopped after repeated pane read failures"
		case emptyReads >= 2:
			endReason = "the dialog is gone"
		}

		was, head, current := w.ObserveDialog(session, gen, found, endReason != "")
		if !current {
			return
		}
		if logger != nil {
			if readErr != nil && ctx.Err() == nil {
				logger.Printf("allow on %s: pane read failed (%d/%d): %v", pane, readErrors, allowReadErrorLimit, readErr)
			}
			if endReason != "" && (was != "" || readErrors >= allowReadErrorLimit) {
				logger.Printf("allow on %s: %s", pane, endReason)
			} else if was == "" && head != "" {
				logger.Printf("allow on %s not taken: %q still holds the terminal", pane, textfmt.Clip(head, 80))
			}
		}
		if was != head {
			source.DialogChanged() // a list rebuild carries it to the manager, which makes the screen card
		}
		if endReason != "" {
			return
		}
	}
}

// AllowDialog is the first line of the dialog that holds a session's terminal after an allow its Claude did not take,
// "" when there is none.
func (w *Dialogs) AllowDialog(session string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a := w.m[session]; a != nil {
		return a.head
	}
	return ""
}

// ForgetAllowDialog drops what the reads after an allow found on pane: keys went into it (the dialog may be gone).
// The pane is still followed: the next read says whether the dialog went.
func (w *Dialogs) ForgetAllowDialog(pane string) {
	w.mu.Lock()
	for _, a := range w.m {
		if a.pane == pane {
			a.head = ""
		}
	}
	w.mu.Unlock()
}

// BeginDialog replaces an older observation of the same session.
func (w *Dialogs) BeginDialog(session, pane string) int64 {
	w.mu.Lock()
	if w.m == nil {
		w.m = map[string]*allowWatch{}
	}
	w.gen++
	gen := w.gen
	w.m[session] = &allowWatch{pane: pane, gen: gen}
	w.mu.Unlock()

	return gen
}

func (w *Dialogs) WatchingDialog(session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.m[session] != nil
}

// ObserveDialog publishes a read only while the same allow still owns this pane.
func (w *Dialogs) ObserveDialog(session string, gen int64, found string, ended bool) (string, string, bool) {
	w.mu.Lock()
	cur := w.m[session]
	if cur == nil || cur.gen != gen { // a newer allow follows the pane now
		w.mu.Unlock()
		return "", "", false
	}
	was := cur.head
	head := was
	if ended {
		delete(w.m, session)
		head = ""
	} else if found != "" {
		cur.head, head = found, found
	}
	w.mu.Unlock()

	return was, head, true
}
