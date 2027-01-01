package codexterminal

import (
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

func (n Identity) Guess(update codexhome.PaneUpdate, a host.Agent, taken map[string]host.Agent) string {
	if strings.LastIndex(a.Title, " | ") > 0 {
		return "" // a named thread could not be identified: never substitute another conversation from its directory
	}
	cwd := a.ForegroundCwd
	if cwd == "" {
		cwd = a.Cwd
	}
	home := n.PaneHome(a.PaneID)
	postStartup := !n.Tracker.AppearedAtFrom(update, a.PaneID).IsZero()
	matched := ""
	for _, r := range codexhistory.Rollouts(home) {
		id := n.Pool.PublicID(home, r.ID)
		if !n.Tracker.AllowRolloutGuessWith(update, a.PaneID, id, r.Started) {
			continue
		}
		if _, used := taken[id]; !used && !r.Sub && r.Cwd != "" && (r.Cwd == cwd || r.Cwd == a.Cwd) {
			if !postStartup {
				return id
			}
			if matched != "" && matched != id {
				return "" // ambiguous post-startup candidates: refuse to guess
			}
			matched = id
		}
	}
	return matched
}

// ByTitle finds the thread a Codex pane shows by the name in its title (codexrewrite.TitleName). Of several threads with
// that name it keeps prefer (what the host or a start said). A herdr pane with an ambiguous title waits for stronger
// evidence. claimed prevents keeping a stale id when a uniquely matching thread is already taken.
func (n Identity) ByTitle(home string, a host.Agent, prefer string, taken map[string]host.Agent) (bestID string, claimed bool) {
	_, match, ok := codexrewrite.TitleName(a.Title)
	if !ok {
		return "", false
	}
	var best string
	var bestAt time.Time
	matches := 0
	for _, id := range codexhistory.ThreadsNamed(home, match) {
		p := codexhistory.RolloutPath(home, id)
		if p != "" && codexhistory.MetaOf(home, p).Sub {
			continue // a pane shows its conversation, never a subagent's thread
		}
		matches++
		public := n.Pool.PublicID(home, id)
		if _, used := taken[public]; used {
			claimed = true
			continue
		}
		if id == prefer || public == prefer {
			return id, claimed
		}
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && (best == "" || st.ModTime().After(bestAt)) {
			best, bestAt = id, st.ModTime()
		}
	}
	kind := host.ParsePane(a.PaneID).Kind
	if matches > 1 && (kind == host.Herdr || kind == host.HerdrCore) {
		return "", false // an ambiguous name neither identifies a thread nor contradicts a reported id
	}
	return best, claimed
}

type PaneSource interface {
	OtherProduct(string) bool
	ProcessStart(int) string
	ScanRolloutFiles([]codexdiscovery.Process) (map[int][]string, bool)
}

type identityView struct {
	Reads     *PaneReads
	Processes *Processes
	Hooks     *codexhooks.Book
	State     *record.Store
	Source    PaneSource
	Pool      *codexdaemon.Registry
	Tracker   *codexhome.PaneTracker
	Home      string
}

type Identity = identityView

func (n Identity) PaneHome(pane string) string {
	if n.Pool != nil {
		if home, _ := n.Pool.PaneHomes(pane); home != "" {
			return home
		}
	}
	return n.Home
}
