package startflow

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

// Tabs uses the connection's existing critical section so pane binding,
// reclamation and a retry cannot acquire the same tab.
type Tabs struct {
	mu    *sync.Mutex
	state *State
	panes *panes.PaneBook
}

func (l *State) Tabs(mu *sync.Mutex, p *panes.PaneBook) Tabs { return Tabs{mu, l, p} }

// Kept is consulted by terminal reclamation under the connection lock.
func (l *State) Kept(pane string) bool { _, ok := l.kept[pane]; return ok }

type singleLaunch interface {
	Launchable(host.PaneRef) bool
	GuardedClose(context.Context, host.PaneRef, func() error) error
}

// keptStart is the tab of a failed start left open (Keep).
type keptStart struct {
	id      string // the session id the start would have had ("" for an agent whose id it learns later)
	launch  host.Launcher
	created *host.Created
	ws      string
	until   time.Time
	taken   bool // a start holds it (Claim): only that start settles or releases it
	// typed: something was typed into it since its start failed: an answer to its question (start.answer) or the
	// assistant's keys (start.keys). Its question then stays the last line written until the shell prints more, so the
	// start that claims it next waits that out as in a new tab (answeredOf) rather than end at once (keptQuestionWait).
	typed bool
}

// Keep keeps the tab of a start that failed waiting on its shell or on the agent's screen, created, open for
// KeptStartWait instead of closing it, and returns until when: someone may answer the question or look at what
// stopped. Then it is closed (closeNewTab), unless an agent was bound to its pane meanwhile.
func (n Tabs) Keep(launch host.Launcher, created *host.Created, ws, id string) time.Time {
	pane := created.Pane.String()
	until := time.Now().Add(KeptStartWait)
	n.mu.Lock()
	if n.state.kept == nil {
		n.state.kept = map[string]keptStart{}
	}
	n.state.kept[pane] = keptStart{id: id, launch: launch, created: created, ws: ws, until: until}
	n.mu.Unlock()
	time.AfterFunc(KeptStartWait, func() { n.Expire(pane, until) })
	return until
}

// Expire closes the kept tab on pane kept until until, once that has passed, when no agent is bound to it.
func (n Tabs) Expire(pane string, until time.Time) {
	n.mu.Lock()
	v := n.panes.View()
	k, ok := n.state.kept[pane]
	if !ok || k.taken || !k.until.Equal(until) { // a start holding it sets its timer again if it lets it go
		n.mu.Unlock()
		return
	}
	delete(n.state.kept, pane)
	bound := v.Session(pane) != ""
	for _, a := range v.Agents() { // an agent that came up there after all (a stalled claude that went on)
		bound = bound || a.PaneID == pane
	}
	n.mu.Unlock()
	if bound {
		return
	}
	termflow.CloseNewTab(context.Background(), false, k.launch, k.created, k.ws)
}

// A start that ended with shell_waiting or agent_start_stalled keeps its tab (Keep, #2570). Whoever remedies it
// (the assistant's main conversation, through the hub) may type into that tab while it is kept and no agent runs
// there (start.keys), and start again in it (session.start's in_pane) instead of opening another.

// Available is the kept tab of a failed start on pane while it is still kept and no agent runs there.
func (n Tabs) Available(pane string) (keptStart, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.keptStartTabLocked(pane)
}

// keptStartTabLocked is Available with n.mu already held. Reusing a tab needs its expiry, binding and agent checks
// plus its deletion in one critical section, so two session.start requests cannot claim the same kept tab.
func (n Tabs) keptStartTabLocked(pane string) (keptStart, bool) {
	k, ok := n.state.kept[pane]
	if !ok || k.taken || !n.keptTabFreeLocked(pane, k) {
		return keptStart{}, false
	}
	return k, true
}

// keptTabFreeLocked: the kept tab k on pane has not expired, and no session is bound to it nor any agent runs there.
// n.mu is held.
func (n Tabs) keptTabFreeLocked(pane string, k keptStart) bool {
	if !time.Now().Before(k.until) {
		return false
	}
	v := n.panes.View()
	return v.Session(pane) == "" && !v.AgentIn(pane)
}

// ErrStartTabGone refuses typing into, or starting in, a pane that is not a failed start's kept tab (any more): it
// expired, an agent runs there, or it never was one.
var ErrStartTabGone = sessionexec.Refusal("start_tab_gone", "that tab is not a failed start's kept tab any more (it expired, or an agent runs there)", nil)

// startTypingKey carries WithStartTyping's pane.
type startTypingKey struct{}

// WithStartTyping says what is typed with ctx goes into the kept tab of a failed start on pane, to answer the question
// its shell stopped on (start.continue, start.answer, start.keys), the node having checked the tab is still kept and
// no agent runs there. A host that otherwise types text only to an agent it sees in front lets it through then, into
// a terminal it opened itself and that still runs the same process (Orca: typeGate, #17040).
func WithStartTyping(ctx context.Context, pane string) context.Context {
	return context.WithValue(ctx, startTypingKey{}, pane)
}

// TypingPane is the kept tab ctx types into (WithStartTyping), "" for any other typing.
func TypingPane(ctx context.Context) string {
	pane, _ := ctx.Value(startTypingKey{}).(string)
	return pane
}

// The lifecycle of a kept tab that a start is named to (session.start's in_pane, #2570, #9534). One owner per step:
//
//   - keep: startTabFailed keeps the tab (Keep) with an expiry (Expire closes it then).
//   - claim: n.start, sync and async alike, holds it (Claim) before its own checks. Nothing is closed: a held
//     tab is only marked taken, so its expiry, start.keys and another start leave it alone (another start is refused).
//   - use: newTab, the one place a start gets a tab, settles the claim (Claim.tab). It checks the tab again first:
//     one a session was bound to or an agent came up in meanwhile is let go untouched (a new tab instead). Else it
//     starts in the tab, or, for an Orca tab whose one launch is used (orcaHost.Run), closes it and opens a new one.
//     Every check of the start ran before newTab, so a refused start never got here.
//   - roll back: a claim newTab did not settle (the start was refused or failed before a tab), or a close that
//     failed, puts the tab back as kept with its expiry (Claim.release); a failed close also fails the start, so no
//     new tab opens beside the stalled agent that may still run there.
//
// After use the start owns the tab it runs in, as any start does its new tab (startTabFailed keeps or closes it).

// errStartTabTaken refuses a start named to a kept tab another start holds.
var errStartTabTaken = sessionexec.Refusal("start_tab_taken", "another start is using that kept tab", nil)

// ErrKeptTabUnavailable leaves a tab that recovered or expired during its close lookup untouched by the retry.
var ErrKeptTabUnavailable = errors.New("the kept tab is no longer free")

// Claim is a start's hold on a kept tab (Claim). It is used by one start, from one goroutine.
type Claim struct {
	n       Tabs
	pane    string
	k       keptStart
	settled bool
}

// keptClaimKey carries a start's claim from n.start to its newTab (ClaimOf); it never leaves that start.
type keptClaimKey struct{}

// ClaimOf is the claim of the start ctx belongs to, or nil.
func ClaimOf(ctx context.Context) *Claim {
	c, _ := ctx.Value(keptClaimKey{}).(*Claim)
	return c
}

// Claim holds the kept tab on pane for a start. nil, nil: pane is "" or not a kept tab (any more), and the
// start opens a new tab. A tab another start holds is refused.
func (n Tabs) Claim(pane string) (*Claim, error) {
	if pane == "" {
		return nil, nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if k, ok := n.state.kept[pane]; ok && k.taken {
		return nil, errStartTabTaken
	}
	k, ok := n.keptStartTabLocked(pane)
	if !ok {
		return nil, nil
	}
	k.taken = true
	n.state.kept[pane] = k
	return &Claim{n: n, pane: pane, k: k}, nil
}

// tab settles the claim for newTab: the kept tab to start in, or nil, nil once it is closed for a new one (an Orca
// tab whose one launch is used). A tab that did not close is released (still kept) and its error returned.
func (c *Claim) Tab(ctx context.Context) (*host.Created, error) {
	if c == nil || c.settled {
		return nil, nil
	}
	// Checked again now, not only when claimed: the stalled agent may have come up there during the start's checks
	// (its SessionStart hook binds the pane). Such a tab is left as it is, kept until its expiry, which leaves a bound
	// tab open, and the start opens a new tab as for a pane that is not kept.
	c.n.mu.Lock()
	free := c.n.keptTabFreeLocked(c.pane, c.k)
	c.n.mu.Unlock()
	if !free {
		c.Release()
		return nil, nil
	}
	if o, isOrca := c.k.launch.(singleLaunch); !isOrca || o.Launchable(c.k.created.Pane) {
		c.drop()
		return c.k.created, nil
	}
	if err := c.CloseStalledTab(ctx); err != nil {
		c.Release()
		if errors.Is(err, ErrKeptTabUnavailable) {
			return nil, nil // as above: leave a recovered tab open and start in a new one
		}
		return nil, fmt.Errorf("the stalled start's tab did not close, so no new one was opened: %w", err)
	}
	c.drop()
	return nil, nil
}

// CloseStalledTab closes the kept tab of a stalled Orca start, whose one launch is used, for the user's retry to open a
// new one. The local free check is repeated after each terminal lookup, just before sending the close: an agent
// that recovered during lookup is left open (docs/integrations/engines.md "Agents run in a terminal"). This is not
// atomic with recovery after the check or with runtime execution of the close.
func (c *Claim) CloseStalledTab(ctx context.Context) error {
	o, ok := c.k.launch.(singleLaunch)
	if !ok {
		return nil
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return o.GuardedClose(cctx, c.k.created.Pane, func() error {
		c.n.mu.Lock()
		free := c.n.keptTabFreeLocked(c.pane, c.k)
		c.n.mu.Unlock()
		if !free {
			return ErrKeptTabUnavailable
		}
		return nil
	})
}

// drop ends the claim with the tab no longer kept: the start runs in it, or closed it.
func (c *Claim) drop() {
	c.settled = true
	c.n.mu.Lock()
	delete(c.n.state.kept, c.pane)
	c.n.mu.Unlock()
}

// release ends an unsettled claim with the tab kept again until its expiry (a timer for it: its own may have fired
// while it was held; Expire acts once for that expiry). Safe on nil and after tab.
func (c *Claim) Release() {
	if c == nil || c.settled {
		return
	}
	c.settled = true
	k := c.k
	k.taken = false
	c.n.mu.Lock()
	c.n.state.kept[c.pane] = k
	c.n.mu.Unlock()
	time.AfterFunc(time.Until(k.until), func() { c.n.Expire(c.pane, k.until) })
}

func (c *Claim) AwaitingAnswer(pane string) bool { return c.pane == pane && !c.k.typed }
func (c *Claim) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, keptClaimKey{}, c)
}

const PaneLockPrefix = "run-agent-in-pane:"

// Reservation reports one kept pane while the caller holds the connection lock.
func (l *State) Reservation(pane string) (until time.Time, taken, typed, ok bool) {
	k, ok := l.kept[pane]
	return k.until, k.taken, k.typed, ok
}

// MarkKeptTyped notes that something was typed into the kept tab on pane (keptStart.typed).
func (n Tabs) MarkKeptTyped(pane string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if k, ok := n.state.kept[pane]; ok {
		k.typed = true
		n.state.kept[pane] = k
	}
}

// KeptStartWait is the retry window for a tab that stopped on a question.
const KeptStartWait = 10 * time.Minute
