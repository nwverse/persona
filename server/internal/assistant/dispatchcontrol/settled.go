package dispatchcontrol

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SettledAgent is the dispatch-relevant projection of one linked Agent.
type SettledAgent struct {
	MachineID string
	SessionID string
	Active    bool
	LinkedAt  time.Time
}

// SettledTodo is the dispatch-relevant projection of an open to-do and its
// supervision ledger. The root maps its private types into this DTO;
// dispatchcontrol never imports the root package.
type SettledTodo struct {
	ID               string
	Project          string
	Done             bool
	HasSupervision   bool
	SuperState       string
	Waiting          bool // Supervision.Waits != nil
	WaitStatePresent bool // Todo.WaitState != nil
	Phase            string
	Round            int
	LastReviewAt     time.Time
	DoneWhen         []string
	Agents           []SettledAgent
}

// OwnsAgents is the single-Agent handoff ownership predicate over an indexed
// agent list. A finished to-do owns nothing; exactly one active Agent must
// match the machine/session. The host supplies each agent's scalar fields.
func OwnsAgents(done bool, n int, agent func(i int) (machine, session string, active bool), machine, session string) bool {
	if done {
		return false
	}
	found := false
	for i := 0; i < n; i++ {
		m, s, active := agent(i)
		if !active {
			continue
		}
		if found || m != machine || s != session {
			return false
		}
		found = true
	}
	return found
}

// OwnsAgent mirrors the root single-Agent handoff ownership predicate.
func OwnsAgent(done bool, agents []SettledAgent, machine, session string) bool {
	return OwnsAgents(done, len(agents), func(i int) (string, string, bool) {
		a := agents[i]
		return a.MachineID, a.SessionID, a.Active
	}, machine, session)
}

// OwnsAgent mirrors the root single-Agent handoff ownership predicate.
func (t SettledTodo) OwnsAgent(machine, session string) bool {
	return OwnsAgent(t.Done, t.Agents, machine, session)
}

// Eligible reports whether the to-do is a dispatch shadow candidate.
func (t SettledTodo) Eligible(machine, session string) bool {
	return t.HasSupervision && t.SuperState == "" && !t.Waiting && !t.WaitStatePresent &&
		t.Phase != string(assistantwire.TaskPhaseWaiting) && t.OwnsAgent(machine, session)
}

// Criteria returns the Executor criteria for the owning Agent.
func (t SettledTodo) Criteria(machine, session string) ([]string, bool) {
	if !t.OwnsAgent(machine, session) {
		return nil, false
	}
	if !t.HasSupervision {
		return nil, true
	}
	return t.DoneWhen, true
}

// ActiveSince returns the later of the matching active Agent's link time and
// the last review time.
func (t SettledTodo) ActiveSince(machine, session string) (time.Time, bool) {
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == session && a.Active {
			since := a.LinkedAt
			if t.LastReviewAt.After(since) {
				since = t.LastReviewAt
			}
			return since, true
		}
	}
	return time.Time{}, false
}

// SettledPage is the node session-items page the host fetched.
type SettledPage = assistantwire.SessionItems

// SettledRead is the root-owned to-do lookup; the DTO maps the private ledger.
type SettledRead func(machine, session string) (SettledTodo, bool)

// SettledFetch reads one settled page from the node.
type SettledFetch func(context.Context, string, string) (SettledPage, error)

// SettledItems feeds the generic session-item telemetry/folding observer.
type SettledItems func(string, SettledPage)

// SettledLog logs a component observation failure.
type SettledLog func(string, ...any)

// ObserveSettled runs the settled-tool-items dispatch observation: eligibility,
// the shadow-project gate, the page fetch, the re-read identity/round check and
// the turn anchor. All root-owned reads and side effects are injected.
func ObserveSettled(parent context.Context, store SettingStore, machine, session string, followed bool,
	read SettledRead, fetch SettledFetch, items SettledItems, logf SettledLog) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	t, ok := read(machine, session)
	observe := ok && t.Eligible(machine, session) && ShadowProject(ctx, store, t.Project)
	if followed && !observe {
		return
	}
	page, err := fetch(ctx, machine, session)
	if err != nil {
		return
	}
	if !followed {
		items(machine, page)
	}
	if !observe || page.HasNewer || page.SessionID != session {
		return
	}
	latest, ok := read(machine, session)
	if !ok || latest.ID != t.ID || !latest.Eligible(machine, session) || latest.Round != t.Round {
		return
	}
	since, found := latest.ActiveSince(machine, session)
	if !found {
		return
	}
	if _, err := Turn(ctx, store, latest.ID, latest.Project, machine, session, since, page.Items); err != nil {
		logf("dispatch turn observation unavailable: %T", err)
	}
}
