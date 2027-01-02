package codexdaemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type threadData struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Model          string             `json:"model"`
	Effort         string             `json:"reasoningEffort"` // configured now; null (unset) reads as ""
	Preview        string             `json:"preview"`
	Cwd            string             `json:"cwd"`
	Path           string             `json:"path"`
	HistoryMode    string             `json:"historyMode"`
	ParentThreadID string             `json:"parentThreadId"`
	Ephemeral      bool               `json:"ephemeral"`
	Source         json.RawMessage    `json:"source"`
	Turns          []TurnSummary      `json:"turns"`
	Status         RemoteThreadStatus `json:"status"`
}

func (d threadData) CodexThreadID() string { return d.ID }

func (d threadData) parentThread() string {
	if d.ParentThreadID != "" {
		return d.ParentThreadID
	}
	if parent, _, sub := codexdesktop.ParseCodexSourceObject(d.Source); sub {
		return cmp.Or(parent, "parent-managed")
	}
	return ""
}

func (c *Remote) refresh() error {
	snapshot := time.Now()
	c.mu.Lock()
	wait, budget := cmp.Or(c.readWait, codexReadWait), cmp.Or(c.refreshWait, codexRefreshWait)
	c.refreshSeq++
	snapSeq := c.refreshSeq
	beforeEpochs := make(map[string]uint64, len(c.threads))
	for _, t := range c.threads {
		if t.publicID != "" {
			beforeEpochs[t.publicID] = c.pool.exits.Epoch(t.publicID)
		}
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, budget)
	defer cancel()
	ids, err := c.loaded(ctx)
	if err != nil {
		return err
	}
	loadedSet := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if nodeclient.ValidSessionID(raw) {
			loadedSet[raw] = true
		}
	}
	seenRevision := map[string]uint64{}
	next := map[string]Thread{}
	known := map[string]Thread{}
	var reads []string
	waiting, ephemeral := 0, 0
	now := time.Now()
	c.mu.Lock()
	for _, raw := range ids {
		if _, dup := known[raw]; dup || !nodeclient.ValidSessionID(raw) {
			continue
		}
		t := c.threads[raw]
		if _, discarded := c.discardedStarts[raw]; discarded {
			known[raw] = Thread{}
			continue
		}
		seenRevision[raw] = t.revision
		if t.provisional {
			// Keep provisional coldResume state out of refresh's server-confirmed copy so a rolled-back
			// provisional thread is never resurrected as provisional or joined.
			t.provisional = false
			t.joined = false
			t.pinnedSeq = 0
			t.ready = nil
		}
		known[raw] = t
		if c.seen[raw].ephemeral {
			// Read once and found to be the app-server's own background job: never a session, so not read again
			// while it stays loaded.
			ephemeral++
			continue
		}
		if b, ok := c.slow[raw]; ok && now.Sub(b.at) < codex.RetryWait(b.fails)-codex.RetrySlack {
			// Timed out lately: keep the last copy until its next read is due.
			if t.id != "" {
				next[raw] = t
			}
			waiting++
			continue
		}
		reads = append(reads, raw)
	}
	c.readOrder(reads)
	c.mu.Unlock()
	results := ReadBatchConcurrently(ctx, reads, codexReadWorkers, wait, func(rctx context.Context, raw string) (threadData, error) {
		var reply struct {
			Thread threadData `json:"thread"`
		}
		err := c.wire.Call(rctx, "thread/read", readTurnParams{ThreadID: raw, IncludeTurns: false}, &reply)
		return reply.Thread, err
	})
	// Backoff counts from when the reads ended: a refresh that waited out a slow read is followed by the next at once.
	ended := time.Now()
	failed, cut, timedOut, settled := 0, 0, map[string]bool{}, map[string]bool{}
	// readEnded, readCut: its thread/read went out and ended on its own, or went out and the refresh's time ran out
	// first (codexSeen).
	readEnded, readCut, found := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var firstErr error
	for i, raw := range reads {
		t := known[raw]
		r := results[i]
		readEnded[raw], readCut[raw] = r.Asked() && !r.Cut(), r.Asked() && r.Cut()
		if r.Cut() || r.Err() != nil {
			// Still loaded, just not read this time (a slow or failed call): keep the last copy and its asks.
			if r.Cut() {
				cut++
			} else {
				if failed == 0 {
					firstErr = r.Err()
				}
				failed++
				timedOut[raw] = errors.Is(r.Err(), context.DeadlineExceeded)
				settled[raw] = !timedOut[raw]
			}
			if t.id != "" {
				next[raw] = t
			}
			continue
		}
		settled[raw] = true
		d := r.Data()
		// Ephemeral threads are Codex's own background jobs (a title, say): no rollout, never resumable, and they stay
		// loaded as "active" after they finish. Not a conversation, so not a session; and since a thread is ephemeral
		// or not from its creation, not read again while it stays loaded (codexSeen).
		if d.ID == raw && d.Ephemeral {
			found[raw] = true
		}
		if d.ID != raw || d.Status.Type() == "notLoaded" || d.Ephemeral {
			continue
		}
		path := codexhistory.RolloutPath(c.spec.Home, raw)
		public, discarded := c.registerLoaded(raw, path)
		if discarded {
			continue
		}
		t.id, t.publicID, t.title, t.cwd = raw, public, cmp.Or(d.Name, d.Preview), localpath.StripWinExtendedPath(d.Cwd)
		t.path = localpath.StripWinExtendedPath(d.Path)
		if d.Model != "" { // an app-server that reports a thread's settings (older ones do not: keep what join said)
			t.model, t.effort = d.Model, d.Effort
		}
		t.parent = d.parentThread()
		if t.parent != "" && nodeclient.ValidSessionID(t.parent) {
			// Keep the raw thread ID: decorateCodexSessionIn maps ancestry to public IDs once.
			c.pool.Register(c.spec.Home, t.parent, "")
		}
		if t.files == nil {
			t.files = map[string][]string{}
		}
		t.status = d.Status.SessionStatus()
		if d.Status.Type() == "active" {
			t.archived = false
			t.interrupted = false
		} else {
			t.turn = ""
			t.resetLiveTurn()
			if t.archived && t.status == proto.StatusDone {
				t.status = proto.StatusIdle
			}
		}
		t.turn, t.interrupted = ResolveTurns(d.Turns, t.ended, d.Status.Type(), t.turn, false, t.interrupted)
		next[raw] = t
	}
	if failed > 0 || cut > 0 {
		c.pool.logf("%s", FormatReadFailures(c.spec.ID, len(reads), failed, cut, waiting, ephemeral, timedOut, firstErr, ctx.Err()))
	}
	c.mu.Lock()
	if !c.release.SetLoaded(snapSeq, loadedSet) {
		c.mu.Unlock()
		return nil
	}
	for raw, at := range c.discardedStarts {
		delete(next, raw)
		if _, listed := known[raw]; !listed && snapshot.Sub(at) > budget {
			delete(c.discardedStarts, raw)
		}
	}
	slow := map[string]codexSlowRetry{}
	seen := make(map[string]codexSeen, len(known))
	for raw := range known { // threads no longer loaded are forgotten
		if b, ok := c.slow[raw]; timedOut[raw] {
			b.at, b.fails = ended, b.fails+1
			slow[raw] = b
		} else if ok && !settled[raw] {
			slow[raw] = b // still waiting, or its read was cut short
		}
		s := c.seen[raw]
		s.ephemeral = s.ephemeral || found[raw]
		// A refresh that ran alongside may have asked later: keep its stamp.
		if readEnded[raw] && s.read.Before(now) {
			s.read = now
		}
		if readCut[raw] && s.cut.Before(now) {
			s.cut = now
		}
		seen[raw] = s
	}
	c.slow, c.seen = slow, seen
	// Preserve events that arrived during metadata RPCs; metadata never overwrites a joined thread's current turn.
	for raw, t := range next {
		if old, ok := c.threads[raw]; ok {
			t.queueEpoch, t.queueClosed = old.queueEpoch, old.queueClosed
			t.personaTurn, t.startingPersonaTurn, t.externalTurn = old.personaTurn, old.startingPersonaTurn, old.externalTurn
			t.permissions = old.permissions
			t.plan = old.plan
			t.checklist = old.checklist
			if old.revision != seenRevision[raw] || old.provisional {
				t.joined, t.archived, t.turn, t.partial, t.liveItemID, t.liveTurnID, t.liveKind, t.livePhase, t.liveStreaming, t.startedTools, t.priorTools, t.completedLiveItems, t.files, t.status, t.revision, t.buffer, t.lastDelta = old.joined, old.archived, old.turn, old.partial, old.liveItemID, old.liveTurnID, old.liveKind, old.livePhase, old.liveStreaming, old.startedTools, old.priorTools, old.completedLiveItems, old.files, old.status, old.revision, old.buffer, old.lastDelta
				t.failure, t.failureKind, t.ended, t.interrupted = old.failure, old.failureKind, old.ended, old.interrupted
				t.serviceTier, t.serviceTierRevision = old.serviceTier, old.serviceTierRevision
				t.model, t.effort = old.model, old.effort // an effort just set (codex_effort.go) over a read from before it
				t.path, t.title = old.path, old.title
				t.provisional, t.pinnedSeq, t.ready = old.provisional, old.pinnedSeq, old.ready
			}
			if old.status == proto.StatusBlocked && t.turn != "" && t.turn == old.turn {
				t.status = proto.StatusBlocked
			}
		} else if t.provisional || t.joined || t.ready != nil {
			// A provisional pre-registration rolled back while this refresh was in flight: keep only the
			// server-confirmed loaded thread as non-provisional and unjoined.
			t.provisional = false
			t.joined = false
			t.pinnedSeq = 0
			t.ready = nil
		}
		t.personaTurn, t.externalTurn = ResolveExternalTurn(t.status, t.turn, t.personaTurn, t.startingPersonaTurn, t.externalTurn)
		next[raw] = t
	}
	// A local start after this snapshot owns the first turn and its settings. A cold resume also
	// stays in the registry when an older loaded list omits it or the resume is still provisional.
	for raw, old := range c.threads {
		_, listed := next[raw]
		if old.created.After(snapshot) || (!listed && (old.provisional || old.pinnedSeq > snapSeq)) {
			next[raw] = old
		}
	}
	for _, a := range c.asks {
		if t, ok := next[a.thread]; ok {
			t.status = proto.StatusBlocked
			next[a.thread] = t
		} else {
			a.cancel()
		}
	}
	var gone []Thread
	for raw, t := range c.threads {
		if _, ok := next[raw]; !ok {
			t.plan.stop()
			c.queues.Forget(t.publicID)
			gone = append(gone, t)
		}
	}
	for raw, t := range next {
		if t.queueEpoch == nil {
			t.queueEpoch = new(byte)
			next[raw] = t
		}
	}
	c.threads = next
	c.mu.Unlock()
	for _, t := range gone { // no longer loaded: an effort still waiting for its next turn is not for a later one
		c.pool.dropCodexPending(t.publicID, c.generation, t.id)
		if !loadedSet[t.id] {
			c.pool.exits.NoteUnloadedFenced(t.publicID, c.spec.ID, beforeEpochs[t.publicID])
		}
	}
	return nil
}

// readOrder builds each read's busy/read/cut facts under c.mu and delegates
// the stable ordering to SortReadOrder (W9-A5a). Callers hold c.mu.
func (c *Remote) readOrder(reads []string) {
	facts := make(map[string]ReadFact, len(reads))
	for _, raw := range reads {
		t := c.threads[raw]
		se := c.seen[raw]
		facts[raw] = ReadFact{
			Busy: t.status == proto.StatusWorking || t.status == proto.StatusBlocked,
			Read: se.read,
			Cut:  se.cut,
		}
	}
	SortReadOrder(reads, facts)
}

// codexSlowRetry is the attempt stamp of one thread whose read was slow (codexRemote.slow).
type codexSlowRetry struct {
	at    time.Time // when the last read attempt ended
	fails int
}

type History interface {
	Invalidate(string)
	Selection(string) (model, effort string)
	Current(string, os.FileInfo) (model, effort string)
}

// Resolve paths before taking the remote lock. A discarded start must never
// be registered again, even if the discard ran during a slow filesystem read.
func (c *Remote) registerLoaded(raw, path string) (public string, discarded bool) {
	home := canonicalCodexHome(c.spec.Home, c.pool.home)
	for {
		update := c.pool.resolveSource(home, raw, path, os.Stat)
		c.mu.Lock()
		if _, discarded := c.discardedStarts[raw]; discarded {
			c.mu.Unlock()
			return "", true
		}
		id, retry, _ := c.pool.publishSource(update, false)
		c.mu.Unlock()
		if !retry {
			return id, false
		}
	}
}
