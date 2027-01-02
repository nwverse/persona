package node

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxRuntimeKeepSessions caps the kept session list forwarded to runtime companions.
const maxRuntimeKeepSessions = 512

// setKept replaces the sessions that are always listed; the next list has them. A runtime's session ("agy-<uuid>")
// is one too: its rows are bounded by the same keep (agy_desktop_pids.go, agy_idle_compact.go) and forwarded to
// connected runtimes so their recent-session caps do not evict active conversations.
func (n *Node) setKept(ids []string) bool {
	binding := n.runtimeLink.Load()
	m := map[string]bool{}
	for _, id := range ids {
		if validID(id) || runtimeowner.SessionID(id) {
			m[id] = true
		}
	}
	changed := n.listPolicy.ReplaceKeep(m)
	sessionlist.ForgetOfflineScan()
	if changed && binding != nil {
		binding.SetKeep(n.listPolicy.KeepSessionIDs())
	}
	return changed
}

// alwaysListed are the sessions the offline scan lists whatever the desktop app's index says of them: the kept ones
// (the main conversation) and "Branch to New Chat"'s copies (fork.go).
func (n *Node) alwaysListed() map[string]bool {
	out := map[string]bool{}
	for id := range n.listPolicy.KeepSnapshot() {
		out[id] = true
	}
	n.mu.Lock()
	for id := range n.forked {
		out[id] = true
	}
	n.mu.Unlock()
	return out
}

func (n *Node) scanOffline() []proto.Session {
	var out []proto.Session
	files := n.globProjects("*", "*.jsonl")
	n.metadata().Prune(n.offlineCacheKey(), files)
	// Which count a transcript is listed under: the assistant's conversations are counted on their own (a script running
	// `claude -p` hundreds of times a day filled the 80 newest with its sessions, and the "Chat" tab lost every conversation
	// quieter than a couple of hours, #2105); kept ones are not counted.
	const (
		others = iota
		assistants
		keptOnes
		desktopOnes // the desktop app's unarchived sessions, whatever their age (claudedesktop.go)
		// desktopFolded: the ones of them a client draws under another row, not as a row (a side session or a fork under
		// the session it came from, a scheduled task's earlier runs under its newest): counted apart, so they do not
		// take the places of the sessions the sidebar lists at the top level (#15279).
		desktopFolded
		spaceOnes // transcripts whose directory is inside a Space: outside the others' 80 and held for 30 days
	)
	type cand struct {
		path    string
		st      os.FileInfo
		count   int
		oneShot bool
	}
	var cands []cand
	keep := n.listPolicy.KeepSnapshot()
	n.mu.Lock()
	forked := maps.Clone(n.forked) // "Branch to New Chat"'s copies (fork.go)
	n.mu.Unlock()
	unlisted := n.runtimes.UnlistedTranscripts() // sessions of a runtime's own that it no longer lists (runtimeunlisted.go)
	// The desktop app's sessions as its sidebar lists them (claudedesktop.go).
	desktop := claudedesktop.ReadIndex(n.home)
	desktopProjects := map[string]string{}
	ownedOnly := n.personaStartedSessionsOnly.Load()
	elig := n.newEligCtx(keep, forked, unlisted, desktop)
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || n.processes.RoundParent(n.state, id) != "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if keep[id] { // the main conversation: listed however long it has been quiet and however busy the machine
			cands = append(cands, cand{p, st, keptOnes, false})
			continue
		}
		// In the desktop app's sidebar: listed however long it has been quiet, and however little it says yet.
		inDesktop := desktop.Listed(id)
		age := time.Since(st.ModTime())
		if !inDesktop && (age > sessionexec.SpaceOfflineWindow ||
			(st.Size() < 2048 && !forked[id] && (!ownedOnly || !n.state.OwnsLaunch(id)))) {
			continue
		}
		// Pre-classify and drop stale non-Space transcripts in memory before touching disk for oneShotRun;
		// oneShotRun is deferred to the newest-first pass after the per-bucket cap (#15522, agent_session_eligible.go).
		base := filepath.Base(filepath.Dir(p))
		assistant := elig.own().assistantProject(base)
		if !assistant && !forked[id] && n.listPolicy.Filtered(n.home, "claude", p) {
			continue
		}
		assistantSpace := assistant && sessionexec.OfflineAssistantSpace(n.home, base)
		if assistant && !assistantSpace {
			if !inDesktop && age > sessionexec.OfflineWindow {
				continue // the assistant's own quiet transcripts keep their existing window
			}
			cands = append(cands, cand{p, st, assistants, false})
			continue
		}
		if inDesktop { // counted on their own: they neither take the others' 80 nor are pushed out by them
			count := desktopOnes
			if desktop.Parents[id] != "" {
				count = desktopFolded
			}
			cands = append(cands, cand{p, st, count, false})
			continue
		}
		var stateCwd string
		if n.state != nil {
			if state, ok := n.state.Get(id); ok {
				stateCwd = state.Cwd()
			}
		}
		checkOneShot := !assistant && !forked[id] && !unlisted[id]
		switch sessionexec.OfflineBucket(age, stateCwd, assistantSpace, base) {
		case -1:
			continue
		case 0:
			cands = append(cands, cand{p, st, others, checkOneShot})
			continue
		case 1:
			cands = append(cands, cand{p, st, spaceOnes, checkOneShot})
			continue
		}
		if checkOneShot && n.oneShotRun(id, base, p, st, elig.persona) {
			continue
		}
		m := n.metadata().Quick(p, st)
		inSpace := identity.InSpace(n.assistantHome(id, cmp.Or(m.Tail().Cwd, m.Tail().Start)))
		if age > sessionexec.OfflineWindow && !inSpace {
			continue
		}
		if inSpace {
			cands = append(cands, cand{p, st, spaceOnes, false})
		} else {
			cands = append(cands, cand{p, st, others, false})
		}
	}
	// Newest first, and only what is listed counts: a session the filters below leave out (a blocked or out-of-scope
	// directory, a probe that never said anything, an older copy) took one of the 80 and pushed a listed one out.
	slices.SortStableFunc(cands, func(a, b cand) int {
		return cmp.Or(b.st.ModTime().Compare(a.st.ModTime()), cmp.Compare(a.path, b.path))
	})
	limit := [...]int{others: 80, assistants: sessionexec.MaxAssistantOffline, keptOnes: len(cands), desktopOnes: claudedesktop.MaxOffline,
		desktopFolded: claudedesktop.MaxFolded, spaceOnes: sessionexec.MaxSpaceOffline}
	var counted, ownedCounted [len(limit)]int
	listed, shown := map[string]bool{}, map[string]bool{}
	prewarm := sessionexec.NewOfflineWavePrewarmer(len(cands), limit[:], 0,
		func(j int) sessionexec.OfflineWaveSpec {
			id := strings.TrimSuffix(filepath.Base(cands[j].path), ".jsonl")
			return sessionexec.NewOfflineWaveSpec(id, cands[j].count, ownedOnly && n.state.OwnsLaunch(id), !keep[id] && !forked[id] && desktop.Hidden(id, nil))
		},
		func(j int) (metadata.Meta, bool) {
			cj := cands[j]
			jid := strings.TrimSuffix(filepath.Base(cj.path), ".jsonl")
			if cj.oneShot && n.oneShotRun(jid, filepath.Base(filepath.Dir(cj.path)), cj.path, cj.st, elig.persona) {
				return metadata.Meta{}, true
			}
			return n.metadata().Read(cj.path, cj.st), false
		},
	)
	for i, c := range cands {
		id := strings.TrimSuffix(filepath.Base(c.path), ".jsonl")
		if listed[id] {
			continue // an older copy in another config directory (newest first): it used to win, and list the session twice
		}
		owned := ownedOnly && n.state.OwnsLaunch(id)
		if counted[c.count] >= limit[c.count] && (!owned || ownedCounted[c.count] >= limit[c.count]) {
			continue
		}
		m, skipped := prewarm.Eval(i, counted[:], ownedCounted[:], listed)
		if skipped {
			continue
		}
		listed[id] = true
		if !keep[id] && !forked[id] && desktop.Hidden(id, shown) {
			continue // an archived session of the desktop app, or a transcript its session went on from
		}
		// Whether the transcript belongs in this node's Agent work at all, and where it is listed: a launcher health
		// check's run, a session deleted in the desktop app, a directory outside this node's scope or blocked, and
		// another Persona's assistant conversation on this computer are all left out here (agent_session_eligible.go).
		title, cwd, ok := n.claudeAgentEligible(elig, id, c.path, c.st, m, c.count == assistants || c.count == spaceOnes, c.count == desktopOnes || c.count == desktopFolded)
		if !ok {
			continue
		}
		n.localTranscripts.Paths().SetNow(id, c.path)
		s := proto.Session{
			SessionID: id, Title: title, Cwd: cwd, Status: proto.StatusOffline, Model: n.shownModel(id, m.Tail().Model),
			Agent: "claude", AgentSurface: m.Tail().Surface,
			Subagents: subagentlife.List(id, subagentlife.Directory(c.path), nil, n.subagentRunning(c.path)),
			LastText:  metadata.Snippet(m.Tail().LastText), UpdatedAt: metadata.LastUsed(m, c.st), Rev: c.st.Size(),
			Goal: m.Goal(), Plan: m.Plan(),
		}
		m.PutActivity(&s)
		n.setSessionContext(&s, m)
		m.Failure().Set(&s) // Preserve the full gateway error and its reset after the terminal Agent exits.
		s.ModelFallback = m.Tail().ModelFallback
		n.setModelRestore(&s, c.path, m)
		n.terminalModesRow(&s, m)
		metadata.Untitled(&s, m)
		if m.Tail().AgentIntroduced {
			s.SetAgentIntroduced(true)
		}
		n.orcaHeads.Note(id, m.Tail().First, c.path, func(path string) (string, bool) { return runtimereg.ForkedFrom(path, validID) }) // a worker Orca dispatched (orcaworkers.go)
		n.desktopWorkspace().DecorateSession(&s, desktop, desktopProjects)
		out = append(out, s)
		shown[id] = true
		counted[c.count]++
		if owned {
			ownedCounted[c.count]++
		}
	}
	return out
}

func (source codexCLI) CodexAssistantsAtRestIn(seen map[string]bool, pass *listRound) []proto.Session {
	n := source.n
	if n.state == nil || n.codexPool == nil {
		return nil
	}
	cwds := n.state.CodexAssistantCwds()
	keep := n.listPolicy.KeepSnapshot()
	type cand struct {
		id, path, cwd string
		st            os.FileInfo
	}
	var cands []cand
	for id, stored := range cwds {
		if seen[id] {
			continue
		}
		cwd := n.resolvedCodexAssistantDir(id, stored, pass.codexFacts())
		if cwd == "" {
			continue
		}
		src, ok := n.codexAssistantResumeSource(id, pass.rolloutFacts())
		if !ok {
			continue
		}
		path := codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.rolloutFacts().reads())
		if path == "" {
			continue
		}
		st, err := pass.files().Stat(path)
		if err != nil || filepath.Base(filepath.Dir(path)) == "archived_sessions" ||
			!keep[id] && time.Since(st.ModTime()) > sessionexec.OfflineWindow {
			continue
		}
		cands = append(cands, cand{id, path, cwd, st})
	}
	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(b.st.ModTime().Compare(a.st.ModTime()), cmp.Compare(a.id, b.id))
	})
	var out []proto.Session
	quiet := 0
	for _, c := range cands {
		if !keep[c.id] {
			if quiet++; quiet > sessionexec.MaxAssistantOffline {
				continue
			}
		}
		m := n.metadata().Read(c.path, c.st)
		s := proto.Session{
			SessionID: c.id, Title: m.Tail().Title, Cwd: c.cwd, Status: proto.StatusOffline, Model: m.Tail().Model, Agent: "codex",
			LastText: metadata.Snippet(m.Tail().LastText), UpdatedAt: metadata.LastUsed(m, c.st), Rev: c.st.Size(), Goal: m.Goal(), Plan: m.Plan(),
		}
		m.PutActivity(&s)
		setContext(&s, m)
		s.ModelFallback = m.Tail().ModelFallback
		s.PermissionMode, s.Effort = n.currentModes(c.id, m)
		metadata.Untitled(&s, m)
		n.decorateIn(&s, pass)
		out = append(out, s)
	}
	return out
}

var nonAlnum = lazyre.New(`[^A-Za-z0-9]`)

func (n *Node) assistantHome(id, cwd string) string {
	if n.state == nil {
		return cwd
	}
	if st, ok := n.state.Get(id); ok && (identity.IsAssistantDir(st.Cwd()) || identity.InSpace(st.Cwd())) && !n.unlistedAssistantDir(st.Cwd()) {
		return st.Cwd()
	}
	return cwd
}

func isLauncherCheckRun(path string, m metadata.Meta) bool {
	base := filepath.Base(filepath.Dir(path))
	if !sessionexec.LauncherCheckProject(base) {
		return false
	}
	st, err := os.Stat(m.Tail().Start)
	return sessionexec.LauncherCheckRun(base, m.Tail().Start, err == nil && st.IsDir())
}

func (c claudeCLI) Offline() sessionlist.Offline {
	return sessionlist.NewOffline(c.n.home, c.n.offlineCacheKey(), c.n.scanOffline)
}
