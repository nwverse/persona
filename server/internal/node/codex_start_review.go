package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Only the goroutine holding the resident start receipt can move completion
// to a new connection. Duplicates wait on that receipt, including over a reconnect.
type startOwnerKey struct{}
type startOwnerRef struct{ owner *Node }

func startOwner(ctx context.Context, original *Node) *Node {
	if ref, _ := ctx.Value(startOwnerKey{}).(*startOwnerRef); ref != nil && ref.owner != nil {
		return ref.owner
	}
	return original
}

var codexReviewWait = 10 * time.Minute

// A transport ending is not a cancellation of a reserved start. Keep explicit
// cancellation for local callers and the absolute review deadline in all cases.
func (n *Node) reviewContext(ctx context.Context) (context.Context, context.CancelFunc) {
	conn := rpc.ConnContext(ctx)
	if ctx.Value(startOwnerKey{}) == nil || n.keeper() == nil || conn == ctx {
		return context.WithTimeout(ctx, codexReviewWait)
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), codexReviewWait)
	stop := context.AfterFunc(ctx, func() {
		if n.peer.Err() == nil && conn.Err() == nil {
			cancel()
		}
	})
	return detached, func() { stop(); cancel() }
}

func (n *Node) reviewOwner() *Node {
	if n.peer != nil && n.peer.Err() == nil {
		return n
	}
	if next, ok := n.switches().serving().(*Node); ok && next.peer != nil && next.peer.Err() == nil {
		return next
	}
	return nil
}

// The card has no trust action. The owner can inspect individual hooks in
// Codex. The irreversible decision flag also excludes scoped credentials.
// The Codex observer namespace excludes autonomous, standing and delegated answers.
func codexReviewCard(ctx context.Context, frame *codexstart.Review, session, cwd string) proto.Interaction {
	lang := i18n.From(ctx)
	until, _ := ctx.Deadline()
	return proto.Interaction{
		ID: "codex-start-" + randHex(16), Agent: "codex", SessionID: session, Cwd: cwd,
		Kind: proto.IxQuestion, ToolName: "codex_start_hooks", Private: true, Reversible: new(false),
		Resumable: true, CanCancel: true, CreatedAt: time.Now().UTC(), ExpiresAt: until.UTC(),
		Questions: []proto.Question{{
			Question: i18n.T(lang, "node-codex-start.review_wait", i18n.Args{"count": frame.Count()}),
			Options: []proto.QuestionOption{
				{Label: i18n.T(lang, "node-codex-start.review_terminal")},
				{Label: i18n.T(lang, "node-codex-start.review_without")},
				{Label: i18n.T(lang, "node-codex-start.review_cancel")},
			},
		}},
	}
}

func (n *Node) askCodexReview(ctx context.Context, ix proto.Interaction) proto.Resolution {
	res, ok, err := nodeassistant.AskResumable(ctx, ix, n.keeper() != nil,
		func(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
			if owner := n.reviewOwner(); owner != nil {
				return owner.askOnce(ctx, ix)
			}
			return proto.Resolution{}, false, hooks.ErrDisconnected
		}, func(err error) bool { return errors.Is(err, hooks.ErrDisconnected) }, nil)
	if err != nil || !ok {
		return proto.Resolution{Dismiss: true}
	}
	return res
}

type codexStartReview struct {
	n             *Node
	created       *host.Created
	frame         *codexstart.Review
	prepared      *codexPreparedThread
	pid           int
	birth, thread string
	// A replacement must never be closed. After a native argv prompt may
	// have run, neither close nor re-send it on a missing acknowledgement.
	replaced, released bool
}

var errReviewChanged = errors.New("Codex startup terminal changed")

// inspect pins reads and the single allowed key to the original process.
// Orca can reuse a pane key after replacing its terminal. Its creation receipt
// fences the write itself, including a replacement after the last read.
func (r *codexStartReview) inspect(ctx context.Context) (string, func() error, error) {
	n, ref := r.n, r.created.Pane
	pane := ref.String()
	var pid int
	read := func() (string, error) { return n.readPane(ctx, pane, "visible", screen.DialogPaneLines) }
	escape := func() error { return n.sendKeys(ctx, pane, "escape") }
	if ref.Kind == host.Orca {
		h, ok := n.hosts.Get(host.Orca).(*orcaHost)
		if !ok {
			return "", nil, errReviewChanged
		}
		var resume string
		if r.prepared != nil {
			resume = r.prepared.raw
		}
		box, front, err := h.PinStartDialog(ctx, ref, "codex", resume)
		if errors.Is(err, errBoxUnfenced) || errors.Is(err, errNoOrcaTerminal) {
			return "", nil, errReviewChanged
		}
		if err != nil {
			return "", nil, err
		}
		pid = front
		read = func() (string, error) { return box.Read(ctx) }
		escape = func() error { return box.Type(ctx, "\x1b") }
	} else {
		a, err := n.paneAgent(ctx, pane)
		if err != nil {
			return "", nil, err
		}
		if a == nil || a.Agent != "codex" || a.PaneID != pane || a.TabID != r.created.SlotID ||
			a.WorkspaceID != r.created.SpaceID && r.created.SpaceID != "" {
			return "", nil, errReviewChanged
		}
		if id := a.SessionID(); id != "" {
			if r.thread != "" && r.thread != id || r.prepared != nil && id != r.prepared.raw && id != r.prepared.public {
				return "", nil, errReviewChanged
			}
			r.thread = id
		}
		pid = a.ForegroundPID
		if pid == 0 {
			ps, err := n.paneProcesses(ctx, pane)
			if err != nil || len(ps) == 0 {
				return "", nil, errReviewChanged
			}
			pid = ps[0]
		}
	}
	if pid <= 0 || r.pid != 0 && r.pid != pid {
		return "", nil, errReviewChanged
	}
	birth := procStartMarkOf(pid)
	if birth == "" || r.birth != "" && r.birth != birth {
		return "", nil, errReviewChanged
	}
	r.pid, r.birth = pid, birth
	text, err := read()
	if err != nil {
		return "", nil, err
	}
	if procStartMarkOf(pid) != birth {
		return "", nil, errReviewChanged
	}
	return text, escape, nil
}

func reviewComposerReady(text string) bool {
	view := screen.ReadCodex(text)
	return view.View == screen.CodexComposer && view.Draft == "" && len(view.Queued) == 0 &&
		!view.Working && !view.Compacting && !codexLoadingRE.MatchString(text) && !codexBusyStarting(text)
}

// Only one exact answer to this question can authorize input. No key, text,
// default, remembered choice or supervisor decision is ever forwarded.
func reviewAnswer(q proto.Question, res proto.Resolution) (skip, cancel bool) {
	if res.AnsweredBy != "" || res.Late || res.Always || res.Remembered || res.Dismiss || res.AlwaysAllow != nil ||
		len(res.Keys)+len(res.PreKeys)+len(res.Options) > 0 || res.Text != "" || res.Option != "" ||
		res.Action != "" || res.Allow != nil || res.Approve != nil {
		return false, false
	}
	if res.Cancel || len(res.Answers) != 1 {
		return false, res.IsQuestionCancel()
	}
	pick := res.Answers[q.Question]
	return pick == q.Options[1].Label, pick == q.Options[2].Label
}

// wait owns the one pending occurrence. A terminal change retires the card
// before any more input is considered. Only a fresh composer (prepared/empty)
// or the original native argument in a new rollout proves readiness.
func (r *codexStartReview) wait(ctx context.Context, cwd, filePrompt string, began time.Time) (string, error) {
	n, pane := r.n, r.created.Pane.String()
	var session string
	if r.prepared != nil {
		session = r.prepared.public
	}
	ix := codexReviewCard(ctx, r.frame, session, cwd)
	ask, cancel := context.WithCancel(ctx)
	defer cancel()
	var answer <-chan proto.Resolution
	var asked bool
	var reply *proto.Resolution
	var since time.Time
	for {
		if ctx.Err() != nil {
			return "", codexHooksReview(ctx)
		}
		text, escape, err := r.inspect(ctx)
		if err != nil {
			if errors.Is(err, errReviewChanged) || r.pid > 0 && procGone(r.pid, r.birth) {
				r.replaced = true
				return "", codexHooksReview(ctx)
			}
			if since.IsZero() {
				since = time.Now()
			}
			if time.Since(since) >= nodeclient.ResumeWait {
				r.replaced = true
				return "", codexHooksReview(ctx)
			}
		} else if r.frame.Matches(text) {
			since = time.Time{}
			switch {
			case !asked:
				asked = true
				ch := make(chan proto.Resolution, 1)
				answer = ch
				go func() { ch <- n.askCodexReview(ask, ix) }()
			case reply != nil:
				skip, stop := reviewAnswer(ix.Questions[0], *reply)
				reply = nil
				if stop {
					return "", codexHooksReview(ctx)
				}
				if skip && ctx.Err() == nil && time.Now().Before(ix.ExpiresAt) {
					r.released = true
					// A transport error may be a lost reply. Poll for evidence,
					// never issue the key a second time.
					_ = escape()
				}
			}
		} else {
			cancel()
			asked, answer, reply = true, nil, nil
			if err := n.codexStartupFailure(ctx, pane, text, nil); err != nil {
				return "", err
			}
			if codexstart.SignInScreen(text) {
				return "", codexNotLoggedIn()
			}
			if filePrompt == "" && reviewComposerReady(text) && n.reviewOwner() != nil {
				return session, nil
			}
			if filePrompt != "" && !screen.CodexHooksReview(text) && (r.released || screen.ReadCodex(text).View == screen.CodexComposer || codexMessageShown(text, filePrompt)) {
				r.released = true
				if n.reviewOwner() != nil {
					if id := r.firstThread(cwd, filePrompt, began, text); id != "" {
						return id, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", codexHooksReview(ctx)
		case res := <-answer:
			answer, reply = nil, &res
		case <-time.After(codexStartPoll):
		}
	}
}

// The ordinary CLI already has the argument and starts the turn itself. Use
// waiting-row discovery to exclude old, resumed and other panes' threads.
func (r *codexStartReview) firstThread(cwd, prompt string, began time.Time, text string) string {
	n, pane := r.n, r.created.Pane.String()
	w := panes.NewWait("", pane, cwd, began, false, "")
	held := n.codexHeldThreads()
	var match string
	for _, t := range n.newCodexThreads(w, held) {
		if strings.TrimSpace(t.first) != strings.TrimSpace(prompt) || t.began.Before(began.Add(-2*time.Second)) {
			continue
		}
		if r.thread != "" {
			if t.id != r.thread && !n.codexSessionMatchesThread(t.id, r.thread) {
				continue
			}
		} else if held.owner[t.id] != pane && !codexMessageShown(text, prompt) {
			continue
		}
		if match != "" && t.id != match {
			return ""
		}
		match = t.id
	}
	if match != "" && n.claimCodexThread(pane, match) {
		return match
	}
	return ""
}

// Recheck the thread as well as the pane after binding. Someone at the
// terminal could already have submitted work while the card was up.
func (r *codexStartReview) checkFirst(ctx context.Context, owner *Node) error {
	t := r.prepared
	if owner != t.server.n {
		c := owner.readyStartRemote(t.server.spec.Home, t.server.spec.Endpoint)
		if c == nil {
			return startreceipt.UnknownOutcome()
		}
		t.server = c
	}
	if codexstart.HasTurn(t.raw, t.server.wire.call) {
		return startreceipt.UnknownOutcome()
	}
	text, _, err := r.inspect(ctx)
	if err != nil || ctx.Err() != nil || !reviewComposerReady(text) {
		return startreceipt.UnknownOutcome()
	}
	return nil
}
