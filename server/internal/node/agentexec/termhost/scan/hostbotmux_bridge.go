package scan

import (
	"context"
	"iter"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Botmux decorates only sessions with a current or remembered BotMux pane.
type Botmux struct {
	hosts *host.Registry
	panes *panes.PaneBook
	pool  *codexdaemon.Registry
}

func (n Inventory) Botmux(pool *codexdaemon.Registry) Botmux { return Botmux{n.hosts, n.panes, pool} }

type turnSource interface {
	CachedSessionTurns(string) []transcript.BotmuxTurn
	SessionTurns(context.Context, string) ([]transcript.BotmuxTurn, bool)
}

// SessionID identifies a BotMux transcript and reports whether its session can be refreshed.
func (n Botmux) SessionID(sessionID string) (id string, live bool) {
	v := n.panes.View()
	agent, listed := v.AgentOK(sessionID)
	pane := agent.PaneID
	if !listed {
		pane = v.LastPane(sessionID)
	}
	if ref := host.ParsePane(pane); ref.Kind == host.Botmux {
		return ref.ID, listed && agent.AgentStatus != proto.StatusOffline
	}
	return "", false
}

// Apply decorates BotMux wrapper items and overlays structured BotMux turn records for a BotMux session.
// Non-BotMux sessions return items untouched with no decoration and no network calls.
func (n Botmux) Apply(ctx context.Context, sessionID string, f *transcript.File, items []proto.Item, afterSeq bool) []proto.Item {
	ctx, cancel := context.WithTimeout(ctx, botmuxTurnsReadTimeout)
	defer cancel()
	return n.applyBotmux(ctx, sessionID, f, items, false, afterSeq)
}

// Cached is the non-blocking variant for live pushItems: it uses only cached structured turns
// and triggers a bounded asynchronous refresh without holding up the session push lock.
func (n Botmux) Cached(sessionID string, f *transcript.File, items []proto.Item) []proto.Item {
	return n.applyBotmux(context.Background(), sessionID, f, items, true, true)
}

func (n Botmux) applyBotmux(ctx context.Context, sessionID string, f *transcript.File, items []proto.Item, cacheOnly, replacePrefix bool) []proto.Item {
	if len(items) == 0 {
		return items
	}
	bmxSID, live := n.SessionID(sessionID)
	if bmxSID == "" {
		return items
	}
	var turns []transcript.BotmuxTurn
	if h, ok := n.hosts.Get(host.Botmux).(turnSource); ok {
		if cacheOnly || !live {
			turns = h.CachedSessionTurns(bmxSID)
		} else {
			turns, _ = h.SessionTurns(ctx, bmxSID)
		}
	}
	var prefix, suffix []proto.Item
	if f != nil {
		prefix, suffix = f.TurnWindow(items[0].Seq, items[len(items)-1].Seq)
	}
	transcriptID := n.TranscriptID(sessionID)
	if cacheOnly {
		suffix = nil
	}
	if len(prefix) > 0 || len(suffix) > 0 {
		combined := make([]proto.Item, 0, len(prefix)+len(items)+len(suffix))
		combined = append(combined, prefix...)
		combined = append(combined, items...)
		combined = append(combined, suffix...)
		combined = DecorateTurns(combined, turns, transcriptID)
		if replacePrefix && len(prefix) > 0 && slices.ContainsFunc(items, func(item proto.Item) bool {
			return item.Kind == proto.KindToolResult
		}) {
			before := DecorateTurns(prefix, turns, transcriptID)
			changed := ChangedItems(before, combined)
			for index, item := range changed {
				if item.Seq >= items[0].Seq {
					changed = changed[:index]
					break
				}
			}
			if cacheOnly {
				changed = f.WithImages(changed)
			}
			return append(changed, combined[len(prefix):len(prefix)+len(items)]...)
		}
		return combined[len(prefix) : len(prefix)+len(items)]
	}
	return DecorateTurns(items, turns, transcriptID)
}

func (n Botmux) TranscriptID(sessionID string) string {
	if source, ok := n.pool.Source(sessionID); ok {
		return source.Thread()
	}
	return sessionID
}

func DecorateTurns(items []proto.Item, turns []transcript.BotmuxTurn, transcriptID string) []proto.Item {
	return transcript.ApplyBotmuxTurns(transcript.DecorateBotmux(items), turns, transcriptID)
}

// When an updated reply was folded, resend the entire run so replacing the fold preserves its other items.
func ChangedItems(before, after []proto.Item) []proto.Item {
	changed := make([]bool, len(after))
	hasChanges := false
	for index := range before {
		if !reflect.DeepEqual(before[index].Botmux, after[index].Botmux) {
			changed[index] = true
			hasChanges = true
		}
	}
	if !hasChanges {
		return nil
	}
	var out []proto.Item
	index := 0
	for _, item := range transcript.FoldWork(after) {
		end := index + 1
		if item.Fold != nil {
			end = index + item.Fold.Items
		}
		if slices.Contains(changed[index:end], true) {
			out = append(out, after[index:end]...)
		}
		index = end
	}
	return out
}

// Bound the synchronous read on the transcript path.
const botmuxTurnsReadTimeout = 200 * time.Millisecond

// Rollout is a single CLI observation. The list owner supplies available homes.
type Rollout struct {
	home, thread, path, cwd string
	at                      time.Time
	sub                     bool
}

func NewRollout(home, thread, path, cwd string, at time.Time, sub bool) Rollout {
	return Rollout{home, thread, path, cwd, at, sub}
}

// Threads finds the thread of each Codex and compatible variants session botmux lists (pane → the session id the
// node keys it on). botmux does not report it (it keeps the CLI's own id in its store), but it opens every prompt it
// hands these CLIs with <session_id>botmux id</session_id>, so the rollout whose head carries the session's id is its
// thread — the bridge botmux uses itself (Codex's history.jsonl, the compatible CLI's threads table: both say what the
// rollouts say). Only rollouts in the session's working directory are read, each head once; of several (a fork copies
// the head) the most recently written. A session whose rollout is not found (none yet, or a CODEX_HOME / TRAE_HOME of
// its own that this node does not know) is not listed.
func (n Botmux) Threads(agents []host.Agent, traexAgent string, rollouts func(string) iter.Seq[Rollout]) map[string]string {
	out := cursor.BotmuxThreads(agents)
	for _, kind := range []string{"codex", traexAgent} {
		cwds := map[string]bool{}
		var mine []host.Agent
		for _, a := range agents {
			if a.Agent == kind && a.Cwd != "" && host.ParsePane(a.PaneID).Kind == host.Botmux {
				mine = append(mine, a)
				cwds[filepath.Clean(a.Cwd)] = true
			}
		}
		if len(mine) == 0 {
			continue
		}
		type hit struct {
			home, thread string
			at           time.Time
		}
		best := map[string]hit{} // botmux id → its newest rollout
		for r := range rollouts(kind) {
			if r.sub || r.cwd == "" || !cwds[filepath.Clean(r.cwd)] {
				continue
			}
			for _, id := range transcript.BotmuxIDsIn(r.path) {
				if h, ok := best[id]; !ok || r.at.After(h.at) {
					best[id] = hit{r.home, r.thread, r.at}
				}
			}
		}
		for _, a := range mine {
			h, ok := best[strings.ToLower(host.ParsePane(a.PaneID).ID)]
			if !ok {
				continue
			}
			id := h.thread
			if kind == "codex" {
				id = n.pool.PublicID(h.home, id)
			}
			out[a.PaneID] = id
		}
	}
	return out
}

// BotmuxChoice is updated under the engine mutex. The list gate only
// needs to read whether a choice has arrived.
type BotmuxChoice struct {
	enabled *bool
	said    atomic.Bool
	owner   proto.BotmuxOwnerUnionID
}

func (b *BotmuxChoice) Enabled() bool { return b.enabled != nil && *b.enabled }
func (b *BotmuxChoice) Chosen() bool  { return b.enabled != nil }
func (b *BotmuxChoice) Pending() bool { return !b.said.Load() }

func (b *BotmuxChoice) SetOwner(hosts *host.Registry, owner proto.BotmuxOwnerUnionID) {
	b.owner = owner
	b.SyncOwner(hosts)
}
func (b *BotmuxChoice) SyncOwner(hosts *host.Registry) {
	if hosts == nil {
		return
	}
	if h, ok := hosts.Get(host.Botmux).(interface {
		SetOwner(proto.BotmuxOwnerUnionID)
	}); ok {
		h.SetOwner(b.owner)
	}
}

// Choose changes only the optional host. A fallback never overrides a hub choice.
func (b *BotmuxChoice) Choose(on, fallback bool) bool {
	if b.enabled != nil && (fallback || *b.enabled == on) {
		return false
	}
	b.enabled = &on
	b.said.Store(true)
	return true
}

// Reconcile retains every other engine and subscription.
func (b *BotmuxChoice) Reconcile(hosts *host.Registry, path string, open func(string) host.Host) (removed bool) {
	on := b.Enabled()
	all := hosts.All()
	hs := slices.DeleteFunc(slices.Clone(all), func(h host.Host) bool { return h.Kind() == host.Botmux })
	removed = !on && len(hs) < len(all)
	if on && len(hs) == len(all) && path != "" {
		if h := open(path); h != nil {
			hosts.Set(append(hs, h)...)
		}
		b.SyncOwner(hosts)
	} else if removed {
		hosts.Set(hs...)
	}
	return removed
}
