package node

import (
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) codexHomeHasActiveTurn(home string) bool {
	r := n.codices
	if r == nil {
		return true
	} // No inventory means no evidence that restarting is safe.
	home = canonicalCodexHome(home, n.home)
	var remotes []*codexRemote
	sources := map[string]codexSource{}
	live := map[string]bool{}
	r.mu.Lock()
	for _, c := range r.remotes {
		if canonicalCodexHome(c.spec.Home, n.home) == home {
			remotes = append(remotes, c)
		}
	}
	for id, src := range r.threads {
		if canonicalCodexHome(src.home, n.home) == home {
			sources[id] = src
			live[id] = r.liveRollouts[id] != ""
		}
	}
	r.mu.Unlock()
	for _, c := range remotes {
		c.mu.Lock()
		active := false
		for _, t := range c.threads {
			if t.turn != "" || t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.startingPersonaTurn {
				active = true
				break
			}
		}
		c.mu.Unlock()
		if active {
			return true
		}
	}
	n.mu.Lock()
	for id, hook := range n.codexHooks {
		hookHome := firstNonEmpty(hook.Home, codexHomeOf(hook.TranscriptPath), sources[id].home)
		if canonicalCodexHome(hookHome, n.home) != home {
			continue
		}
		if hook.activeTurn() {
			n.mu.Unlock()
			return true
		}
	}
	n.mu.Unlock()
	for id, src := range sources {
		path := src.path
		if path == "" {
			path = rolloutPath(home, src.thread)
		}
		if path == "" {
			if live[id] {
				return true
			}
			continue
		}
		st, err := os.Stat(path)
		if err != nil {
			if live[id] {
				return true
			}
			continue
		}
		if !live[id] && time.Since(st.ModTime()) >= codexFreshWorking {
			continue
		}
		if m := n.meta(path, st); m.turnOpen && !m.turnClosed {
			return true
		}
		if status := n.codexDesktopTurn(path); status == proto.StatusWorking || status == proto.StatusUnknown {
			return true
		}
	}
	// A newly started CLI may not have reached the registry yet. Check recent rollouts in this home too.
	rollouts, readable := rolloutsIn(home, nil)
	if !readable {
		return true
	}
	for _, src := range rollouts {
		if st, err := os.Stat(src.path); err == nil && time.Since(st.ModTime()) < codexFreshWorking && pathWithin(src.path, filepath.Join(home, "sessions")) {
			if m := n.meta(src.path, st); m.turnOpen && !m.turnClosed {
				return true
			}
			if status := n.codexDesktopTurn(src.path); status == proto.StatusWorking || status == proto.StatusUnknown {
				return true
			}
		}
	}
	return false
}

func (hook codexHookState) activeTurn() bool {
	active := hook.status == proto.StatusWorking || hook.status == proto.StatusBlocked || hook.subagent &&
		(hook.Event == codexHookSubagentStart || hook.Event == codexHookPrompt || hook.Event == codexHookPreTool || hook.Event == codexHookPostTool)
	// Long-running tools can be quiet for minutes; elapsed time alone never proves their turn ended.
	return active && (hook.fresh() || hook.ParentPID == 0 || osproc.AliveMine(hook.ParentPID))
}
