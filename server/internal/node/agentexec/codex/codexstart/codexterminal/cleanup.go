package codexterminal

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start already gave its prompt to Codex as an argument. Leaving its dialog open would let it run that prompt
// later without a task tracking it. Close that start's pane before answering, including after cancellation. Unlike
// closeNewTab, failure is retained and reported: a retry must finish this cleanup before creating another pane.
type failedStart struct {
	Launch    host.Launcher
	Created   *host.Created
	Workspace string
	Session   string // only a fresh thread explicitly identified by this pane
	// thread is session's when the start made it and its first message never went in: closed only while nobody has used it.
	Thread *codexdaemon.PreparedThread
}

type FailedStart = failedStart

// used reports that somebody may have used the thread that the start made. Its rollout alone does not tell. Codex is asked
// by the connection that has it or, while none or several list it, by the one that made it; no answer leaves it in doubt.
func (s FailedStart) used(n Cleanup) bool {
	if s.Thread == nil {
		return false
	}
	return s.Thread.Used(n.Pool, s.Session)
}

// dropCodexStart closes the tab of a start that failed and puts away the thread it made: prepared, or the one the start
// names. What could not be closed is kept, so that the next start of the same kind (key) finishes it first.
func (n Cleanup) Drop(ctx context.Context, key string, start FailedStart, prepared *codexdaemon.PreparedThread) error {
	isOrca := n.Site.Orca(start.Launch)
	b, closed := localws.LaunchFrom(ctx), !isOrca
	if b != nil && b.Fresh() && isOrca && !start.used(n) {
		closed = n.Site.CloseBackend(ctx, start.Launch, start.Created, start.Workspace)
	}
	if err := n.Close(ctx, start); errors.Is(err, codexstart.ErrUsed) {
		return err
	} else if err != nil {
		n.Queue.mu.Lock()
		if n.Queue.pending == nil {
			n.Queue.pending = map[string][]FailedStart{}
		}
		n.Queue.pending[key] = append(n.Queue.pending[key], start)
		n.Queue.mu.Unlock()
		return err
	}
	rejected := start.Session
	if prepared != nil {
		rejected = prepared.Public()
		if start.Thread == nil {
			prepared.Discard()
		}
	}
	if b != nil && closed {
		if err := b.ClearConfirmedClosedLaunch(rejected); err != nil {
			n.IO.Logf("codex failed start pane %s: clear backend launch: %v", start.Created.Pane.String(), err)
		}
	}
	return nil
}

// firstMessageFailed ends a start whose thread and terminal are there, but whose first message was refused with err. A
// thread that nobody has used is closed and put away again, so that nothing stays behind that nobody looks after, and
// the refusal says that it is safe to start again. One that was used, or could not be put away whole, stays: the refusal
// names it, and is one that nobody repeats by itself. A message that may have gone in leaves everything as it is.
func (n Cleanup) FirstFailed(ctx context.Context, key string, start FailedStart, prepared *codexdaemon.PreparedThread, err error) error {
	var refused *rpc.Error
	if n.Site.Adopted(ctx) || !errors.As(err, &refused) || sessionexec.DeliveredOf(refused) == sessionexec.DeliveredUnknown {
		return err
	}
	lang, words := i18n.From(ctx), i18n.Args{"reason": refused.Message, "session": prepared.Public(), "pane": start.Created.Pane.String()}
	dropErr := n.Drop(ctx, key, start, prepared)
	if dropErr == nil {
		return &rpc.Error{Code: refused.Code, Message: i18n.T(lang, "node-codex-start.first_message_put_away", words), Data: refused.Data}
	}
	words["why"] = dropErr.Error()
	if errors.Is(dropErr, codexstart.ErrUsed) {
		words["why"] = i18n.T(lang, "node-codex-start.first_message_used")
	}
	return sessionexec.Refusal(proto.CodeAgentStartStalled, i18n.T(lang, "node-codex-start.first_message_left", words), nil)
}

// Retry serializes cleanup only when failed panes are pending. Independent starts do not hold
// this lock while creating their tabs or waiting for threads, and can add failures while a cleanup is in flight.
func (n Cleanup) Retry(ctx context.Context, key string) error {
	if n.Queue.Pending(key) == 0 {
		return nil
	}
	defer n.Exec.Writes().Take("codex-cleanup:" + key)()
	for {
		n.Queue.mu.Lock()
		starts := slices.Clone(n.Queue.pending[key])
		n.Queue.mu.Unlock()
		if len(starts) == 0 {
			return nil
		}
		var failures []error
		for _, start := range starts {
			if err := n.Close(ctx, start); err != nil && !errors.Is(err, codexstart.ErrUsed) {
				failures = append(failures, err)
				continue
			}
			n.Queue.mu.Lock()
			n.Queue.pending[key] = slices.DeleteFunc(n.Queue.pending[key], func(s FailedStart) bool {
				return s.Created == start.Created
			})
			if len(n.Queue.pending[key]) == 0 {
				delete(n.Queue.pending, key)
			}
			n.Queue.mu.Unlock()
		}
		if len(failures) > 0 {
			return errors.Join(failures...)
		}
		// A concurrent start may have added another failed cleanup while these panes were closing.
	}
}

// The first message can be incomplete, so matching it cannot identify an orphan.
// Accept only the thread named by this pane, with a rollout begun by this launch;
// never infer ownership from a common directory or a matching first line.
func (n Cleanup) FailedSession(ctx context.Context, pane string, began time.Time) string {
	held := n.Holders()
	id := ""
	if threads := held.ByPane[pane]; len(threads) == 1 {
		id = threads[0].ID
	} else if len(threads) > 1 {
		return "" // no unique writer identity
	} else {
		a, err := n.Rows.PaneAgent(ctx, pane)
		if err != nil || a == nil || a.Agent != "codex" || !nodeclient.ValidSessionID(a.SessionID()) {
			return ""
		}
		id = n.Pool.PublicID(n.Identity.PaneHome(pane), a.SessionID())
	}
	if owner := held.Owner[id]; owner != "" && owner != pane {
		return ""
	}
	home, thread, ok := n.Site.Thread(id)
	if !ok {
		return ""
	}
	at, _ := ThreadStart(codexhistory.RolloutPath(home, thread))
	if at.IsZero() || at.Before(began.Add(-2*time.Second)) || !n.Panes.Claim(pane, id) {
		return ""
	}
	return id
}

// closeFailedCodexStart closes start's pane and puts its thread away (codexstart.CloseFailed, CloseUnused).
func (n Cleanup) Close(ctx context.Context, start FailedStart) error {
	closing := codexstart.NewAbandonedStart(start.Launch, start.Created, start.Workspace, start.Session)
	failed := failedCodexStart{n: n, FailedStart: start}
	if start.Thread == nil {
		return codexstart.CloseFailed(ctx, closing, failed)
	}
	unlock, free := n.Exec.Writes().TryTake(start.Session) // nothing goes in between the last look and the end
	if !free {
		return codexstart.ErrUsed // something is under way in it, such as a Clear Context that starts it again here
	}
	defer unlock()
	return codexstart.CloseUnused(ctx, closing, failed, func() bool { return start.used(n) },
		func() { start.Thread.KeepRollout(); start.Thread.Discard() }) // it was archived just now, or Codex did not answer
}

// failedCodexStart is a failed start's session on this node (codexstart.FailedSession).
type failedCodexStart struct {
	n Cleanup
	FailedStart
}

func (f failedCodexStart) Drop() {
	f.n.Reports.RevokeSession(f.Session) // before the row goes: no moment with a grant and no session
	f.n.Panes.RemoveAgentIfPane(f.Session, f.Created.Pane.String())
}

func (f failedCodexStart) Stopped() { f.n.State.Stopped(f.Session, proto.StopExit) }

func (f failedCodexStart) Archive(ctx context.Context) (bool, error) {
	return f.n.Site.Archive(ctx, f.Session)
}

func (f failedCodexStart) RunsElsewhere() bool {
	a, live := f.n.Rows.Agent(f.Session)
	return live && a.PaneID != f.Created.Pane.String()
}

func (f failedCodexStart) Interrupt(ctx context.Context) error {
	return f.n.Pool.InterruptSession(ctx, f.Session)
}

func (f failedCodexStart) Release() {
	f.n.Panes.Unclaim(f.Session)
	f.n.Rows.Changed()
}

func (f failedCodexStart) Logf(format string, args ...any) { f.n.IO.Logf(format, args...) }

// PaneGone asks this pane's own herdr server for its layout.
func (f failedCodexStart) PaneGone(ctx context.Context) bool {
	return f.n.Site.Gone(ctx, f.Launch, f.Created)
}

type Failures struct {
	mu      sync.Mutex
	pending map[string][]FailedStart
}

func (q *Failures) Pending(key string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if key == "" {
		return len(q.pending)
	}
	return len(q.pending[key])
}

type CleanupSite interface {
	Orca(host.Launcher) bool
	Adopted(context.Context) bool
	Thread(string) (string, string, bool)
	CloseBackend(context.Context, host.Launcher, *host.Created, string) bool
	Archive(context.Context, string) (bool, error)
	Gone(context.Context, host.Launcher, *host.Created) bool
}

type cleanup struct {
	WaitDriver
	Identity   Identity
	Queue      *Failures
	PaneGrants panes.GrantStore
	Reports    interface {
		RevokeSession(string)
		Revoke(string)
		Verified(string) bool
		MarkVerified(string)
	}
	Site CleanupSite
}

type Cleanup = cleanup
