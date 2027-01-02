package sessionlist

import (
	"cmp"
	"log"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClaudeEvidence provides process identities and the transcript guess of last resort.
type ClaudeEvidence interface {
	ProcessSession(pane string, probe bool, byPID map[int]string) string
	GuessSession(host.Agent, map[string]host.Agent) string
	DefaultHost() string
}
type PaneEvidence interface {
	RuntimePaneSession(host.Agent) string
}
type Claims struct {
	base          map[string]host.Agent
	parked        map[string]bool
	codex, botmux []host.Agent
	threads       map[string]string
}

func (c Claims) CodexPanes() []host.Agent { return c.codex }

// unplaced: a claude in a terminal (not a background session, not parked) runs a session no pane is named after.
func unplaced(procs []string, agents []host.Agent) bool {
	named := map[string]bool{}
	for _, a := range agents {
		if id := a.SessionID(); id != "" {
			named[id] = true
		}
	}
	for _, c := range procs {
		if nodeclient.ValidSessionID(c) && !named[c] {
			return true
		}
	}
	return false
}

// Claim resolves the first seven groups once per survey. The remaining groups
// depend on the current pane view and are re-evaluated after a stale commit.
func (b *Book) Claim(mu *sync.Mutex, book *panes.PaneBook, observations *scan.Processes, owners *Ownership, logger *log.Logger,
	agents []host.Agent, heard map[string]bool, interactive []string, liveByPID map[int]string, parked map[string]claude.ParkedJob, botmuxThreads map[string]string,
	evidence ClaudeEvidence, runtime PaneEvidence, paneCursor *cursor.Local, home string, record func(string) (cursor.LaunchRecord, bool)) Claims {
	m, onList := map[string]host.Agent{}, map[string]bool{}
	var unknown, codex, family, opencode, cursorAgents, botmux []host.Agent
	cursorBound := map[string]string{}
	other := map[string]host.Agent{} // terminal-only agents by their row id (opencode.go)
	contested := contest{}           // sessions live in two hosts at once: an owner is picked below (ownership.go)
	fromProcess := func(pane string) string {
		return evidence.ProcessSession(pane, heard == nil || heard[host.ParsePane(pane).Kind], liveByPID)
	}
	// What the claude in each pane says it runs, for the panes herdr names a session for: herdr takes the session from
	// a SessionStart hook that reported HERDR_PANE_ID, and a claude elsewhere that inherited the variable (botmux's
	// tmux server, first started in a herdr pane, 2026-11-04) reports into the pane too. The pane's own claude wins.
	// Asked only while a terminal claude runs a session herdr names for no pane (the pane's own one, then): one
	// process lookup per pane, kept a minute.
	own := map[string]string{}
	if unplaced(interactive, agents) {
		for _, a := range agents {
			if a.Agent == "claude" && a.SessionID() != "" && a.PaneID != "" {
				if id := fromProcess(a.PaneID); id != "" {
					own[a.PaneID] = id
				}
			}
		}
	}
	mu.Lock()
	v := book.View()
	for _, a := range agents {
		if (a.Agent == "codex" || a.Agent == string(proto.DriverFamilyTraex)) && host.ParsePane(a.PaneID).Kind == host.Botmux || cursor.IsBotmux(a) {
			botmux = append(botmux, a) // after the panes that run their thread themselves
			continue
		}
		if a.Agent == "codex" {
			codex = append(codex, a)
			continue
		}
		if a.Agent == "cursor" { // its native conversation id (cursor-cli-<uuid>), falling back to cursor-<pane> (cursor_pane.go)
			cursorAgents = append(cursorAgents, a)
			if a.PaneID != "" {
				cursorBound[a.PaneID] = v.Session(a.PaneID)
			}
			continue
		}
		if a.Agent == "agy" { // a work agent herdr detects (workagent.go): its own row
			if id := otherSession(a); id != "" {
				other[id] = a
			}
			continue
		}
		if light.IsPiFamily(a.Agent) { // its session: herdr's integration, or the extension in it (pi.go, pifamily.go)
			family = append(family, a)
			continue
		}
		if a.Agent == "opencode" { // its session: herdr's opencode plugin, or the Persona plugin in the server (opencode.go)
			opencode = append(opencode, a)
			continue
		}
		if a.Agent == string(proto.DriverFamilyTraex) { // found by its process, which names its session (the compatible CLI integration)
			if id := a.SessionID(); id != "" {
				m[id] = a
			}
			continue
		}
		if a.Agent != "claude" {
			// An agent nothing here reads is still an agent the user runs: listed with its terminal (opencode.go).
			if OtherAgent(a) {
				if id := otherSession(a); id != "" {
					other[id] = a
				}
			}
			continue
		}
		if id := a.SessionID(); id != "" {
			if p := own[a.PaneID]; p != "" && p != id {
				id = p // reported by a claude outside the pane (above)
			}
			if j, ok := parked[id]; ok {
				// its claude sent the session to the background: the pane shows Claude's agents view, or the job
				if bg := j.ShownIn(a.Title, nodeclient.ValidSessionID); bg != "" {
					if !LiveTaken(m, bg) {
						m[bg] = a
					}
				} else if !LiveTaken(m, id) {
					m[id], onList[id] = claude.OnAgentsList(a), true
				}
				continue
			}
			if LiveTaken(m, id) && a.AgentStatus == proto.StatusOffline {
				continue // the same session runs in another host's pane (botmux's parked row, herdr's resume)
			}
			if crossHost(m, id, a) {
				contested.add(id, m[id], a) // live in another host too: its owner is picked below
				continue
			}
			m[id] = a
			continue
		}
		unknown = append(unknown, a)
	}
	observations.Observe(unknown, time.Now())
	mu.Unlock()
	var omps []familyNote
	for _, a := range family {
		id := runtime.RuntimePaneSession(a)
		if a.Agent == light.AgentOmp && a.PaneID != "" {
			omps = append(omps, familyNote{pane: a.PaneID, session: id}) // the panes that may write a file omp_history.go lists
		}
		if id == "" {
			id = otherSession(a) // nothing reported its session yet: the pane is the row, terminal only (pi.go)
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	b.noteFamilyPanes(mu, omps)
	for _, a := range opencode {
		id := runtime.RuntimePaneSession(a)
		if id == "" {
			id = otherSession(a) // herdr reported no session id (an older integration): the pane is the row, terminal only
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	for _, a := range cursorAgents {
		id := paneCursor.PaneSessionID(home, a, cursorBound[a.PaneID], record)
		if id == "" || LiveTaken(m, id) {
			id = otherSession(a)
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	for id, a := range other {
		if _, taken := m[id]; !taken {
			m[id] = a
		}
	}
	for _, a := range unknown {
		// Without herdr's claude integration the pane's claude process says which session it runs. A pane binding
		// (our start, a hook) comes after it: the bindings of sessions Persona started are kept in the hub's
		// database and come back when node restarts, long after another claude took the pane (2026-10-31: after a
		// redeploy two panes showed sessions they had run days earlier). A guess (title, then newest transcript in
		// the directory) is the last resort — six agents in one repo got each other's tab names that way.
		id := fromProcess(a.PaneID)
		if id != "" {
			// The process file is the pane's session. Remember it so the next empty read (a missed scan, a pid of 0,
			// the socket down) does not fall through to a stale hook binding or the newest transcript — often the
			// parent this pane forked from, whose files stay newer. A new file (/resume, a fork) replaces it.
			observations.Remember(a.PaneID, id)
		} else if remembered := observations.Session(a.PaneID); remembered != "" {
			id = remembered
		}
		if j, ok := parked[id]; ok { // the same, as the pane's own claude tells it
			if bg := j.ShownIn(a.Title, nodeclient.ValidSessionID); bg != "" {
				if !LiveTaken(m, bg) {
					m[bg] = a
				}
			} else if !LiveTaken(m, id) {
				m[id], onList[id] = claude.OnAgentsList(a), true
			}
			continue
		}
		if id != "" && crossHost(m, id, a) { // its own claude runs a session another host's pane lists
			contested.add(id, m[id], a)
			continue
		}
		if id == "" {
			id = book.View().Session(a.PaneID)
			if codexask.IsWaitID(id) {
				id = "" // a Codex that waited for its first message ran here (codex_waiting.go); this agent is another
			}
		}
		if id == "" || LiveTaken(m, id) {
			if observations.Fresh(a.PaneID) {
				continue // its claude has not written sessions/<pid>.json yet; the newest transcript is an older session
			}
			id = evidence.GuessSession(a, m)
		}
		if id != "" {
			m[id] = a
		}
	}
	owners.resolve(evidence, logger, m, contested) // the owner of every session live in two hosts (ownership.go)
	// Codex panes: the thread named in the title (what the pane shows now: a /resume in Codex changes it), else what
	// herdr's Codex integration or our own start said. An unidentified Codex in a herdr tab has its own waiting row.

	return Claims{m, onList, codex, botmux, botmuxThreads}
}

type Decision struct {
	rows             map[string]host.Agent
	manual           []host.Agent
	named            map[*panes.Wait]codexterminal.PaneMatch
	releases         [][2]string
	drop, restore    []*panes.Wait
	guessed, unknown map[string]string
}

func (c Claims) Resolve(view panes.View, tracker *codexhome.PaneTracker, paneUpdate codexhome.PaneUpdate, restartedCodex, hookBefore map[string]string, paneDeadline time.Time, waits codexterminal.WaitDriver, identities codexterminal.Identity) Decision {
	baseM, codex, botmux, botmuxThreads := c.base, c.codex, c.botmux, c.threads
	var guessedCodex, unknownCodex map[string]string
	prevByPane := codexhome.PrevCodexAgentsByPane(view.Agents(), codexask.IsWaitID)
	curM := maps.Clone(baseM)
	var (
		unnamed, manual []host.Agent
		named           = map[*panes.Wait]codexterminal.PaneMatch{}
		codexReleases   [][2]string
		dropManualWaits []*panes.Wait
		restoreWaits    []*panes.Wait
	)
	for _, a := range codex {
		w, needRestore := waits.Plan(view, a.PaneID)
		bound, reported := view.Session(a.PaneID), a.SessionID()
		replacedID, isRestarted := restartedCodex[a.PaneID]
		isRestarted = isRestarted && !view.Starting(a.PaneID)
		if isRestarted {
			if excludedPublic := cmp.Or(prevByPane[a.PaneID], bound, replacedID); excludedPublic != "" && !codexask.IsWaitID(excludedPublic) {
				restartedCodex[a.PaneID] = excludedPublic
				paneUpdate.SetExcluded(a.PaneID, excludedPublic)
			}
			if w != nil && w.Manual() {
				dropManualWaits = append(dropManualWaits, w)
				w, needRestore, bound = nil, false, ""
			}
			if bound != "" && !codexask.IsWaitID(bound) {
				codexReleases = append(codexReleases, [2]string{a.PaneID, bound})
				bound = ""
			}
		}
		if w != nil && needRestore {
			restoreWaits = append(restoreWaits, w)
		}
		if w == nil && reported == "" && codexask.IsWaitID(bound) {
			curM[bound] = a
			continue
		}
		excludedID := tracker.ExcludedIDFrom(paneUpdate, a.PaneID)
		aForID, reported, ignoreHook := codexhome.IsolateRestartedAgent(a, reported, excludedID, hookBefore[a.PaneID], isRestarted)
		look, ok := identities.PaneIdentity(aForID, bound, w != nil, curM, paneDeadline, ignoreHook)
		if ok && excludedID != "" {
			look.ID, look.Named, look.Titled = codexhome.FilterExcludedIdentity(excludedID, look.ID, look.Named, look.Titled)
		}
		if w != nil {
			if ok {
				named[w] = look
			}
			curM[w.ID()] = a
			continue
		}
		if !ok {
			if preserved := codexhome.PreservedUnknownSession(bound, prevByPane[a.PaneID], isRestarted, codexask.IsWaitID); preserved != "" {
				if unknownCodex == nil {
					unknownCodex = map[string]string{}
				}
				unknownCodex[a.PaneID] = preserved
			}
			continue
		}
		id := look.ID
		if _, taken := curM[id]; id == "" || taken {
			kind := host.ParsePane(a.PaneID).Kind
			if kind == host.Herdr || kind == host.HerdrCore {
				if a.PaneID != "" && reported == "" && bound == "" && a.AgentStatus != proto.StatusOffline {
					manual = append(manual, a)
				}
			} else {
				unnamed = append(unnamed, a)
			}
			continue
		}
		curM[id] = a
	}
	for _, a := range botmux {
		id := botmuxThreads[a.PaneID]
		if id == "" || (a.AgentStatus == proto.StatusOffline && LiveTaken(curM, id)) {
			continue
		}
		curM[id] = a
	}
	postByCwd := codexhome.PostStartupCwdCounts(unnamed, view.Starting, func(pane string) time.Time {
		return tracker.AppearedAtFrom(paneUpdate, pane)
	})
	for _, a := range unnamed {
		if view.Starting(a.PaneID) {
			continue
		}
		if !tracker.AppearedAtFrom(paneUpdate, a.PaneID).IsZero() && postByCwd[cmp.Or(a.ForegroundCwd, a.Cwd)] > 1 {
			continue // multiple post-startup candidate panes in one directory: refuse to guess
		}
		if id := identities.Guess(paneUpdate, a, curM); id != "" {
			curM[id] = a
			if guessedCodex == nil {
				guessedCodex = map[string]string{}
			}
			guessedCodex[a.PaneID] = id
		}
	}

	return Decision{curM, manual, named, codexReleases, dropManualWaits, restoreWaits, guessedCodex, unknownCodex}
}

func (c Claims) Parked() map[string]bool                              { return c.parked }
func (d Decision) Rows() map[string]host.Agent                        { return d.rows }
func (d Decision) Manual() []host.Agent                               { return d.manual }
func (d Decision) RestoresWaits() bool                                { return len(d.restore) > 0 }
func (d Decision) Provenance() (map[string]string, map[string]string) { return d.guessed, d.unknown }

// Apply adds the wait and release evidence to the plan, before the pane book
// checks the engine epoch, host sequence and committed merge generation.
func (d Decision) Apply(view panes.View, plan panes.ScanPlan) panes.ScanPlan {
	for _, w := range d.restore {
		plan = plan.WithRestoreWait(w)
	}
	for _, w := range d.drop {
		plan = plan.WithDropManualWait(w)
	}
	for _, r := range d.releases {
		plan = plan.WithReleaseIdle(r[0], r[1])
	}
	for pane := range d.unknown {
		plan = plan.WithPreserveManual(pane)
	}
	for id, prev := range view.Agents() {
		if codexhome.IsCodexAgent(prev.Agent) && prev.PaneID != "" && d.rows[id].PaneID != prev.PaneID && d.unknown[prev.PaneID] == "" {
			plan = plan.WithReleaseIdle(prev.PaneID, id)
		}
	}
	return plan
}
func (d Decision) WithHeard(plan panes.ScanPlan) panes.ScanPlan {
	for w, look := range d.named {
		plan = plan.WithHeard(w, look.Named, look.Titled)
	}
	return plan
}

// LiveTaken: a running agent already has session id in m. An offline one (a parked botmux session) gives way to the
// pane that runs it.
func LiveTaken(m map[string]host.Agent, id string) bool {
	a, ok := m[id]
	return ok && a.AgentStatus != proto.StatusOffline
}

// OtherAgent: an agent herdr reports that no branch of setAgents reads (gemini, amp…): listed with its terminal only.
// A work agent (pi through its extension, cursor and agy through the pane herdr drives) is read elsewhere, so not here.
func OtherAgent(a host.Agent) bool {
	switch a.Agent {
	case "", "claude", "codex", string(proto.DriverFamilyTraex), light.AgentPi, light.AgentOmp, "opencode", "cursor", "agy":
		return false
	}
	return host.ParsePane(a.PaneID).Kind != host.Botmux
}

func otherSession(a host.Agent) string { return light.OtherSessionID(a.Agent, a.PaneID) }
