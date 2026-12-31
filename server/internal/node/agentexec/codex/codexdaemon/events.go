package codexdaemon

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (c *Remote) message(m agentexec.CodexMessage) {
	if len(m.ID) > 0 {
		c.request(m, false)
		return
	}
	c.delivery.Lock()
	defer c.delivery.Unlock()
	c.mu.Lock()
	ready := c.ready
	c.mu.Unlock()
	if !ready {
		return
	}
	var ev RemoteNotification
	if json.Unmarshal(m.Params, &ev) != nil {
		return
	}
	item := ev.Item()
	if m.Method == "serverRequest/resolved" {
		key := codex.RequestKey(ev.RequestID())
		c.mu.Lock()
		c.finished[key] = true
		a := c.asks[key]
		if a != nil && a.thread == ev.ThreadID() {
			delete(c.asks, key)
		}
		c.mu.Unlock()
		c.pool.kept.Settled(ev.ThreadID(), key)
		c.pool.approvals.Settle(c, ev.ThreadID(), key)
		if a != nil && a.thread == ev.ThreadID() {
			if c.pool.peer != nil {
				_ = c.pool.peer.Notify("interaction.dismiss", map[string]string{"id": a.interaction})
			}
			a.cancel()
		}
		return
	}
	c.mu.Lock()
	t, ok := c.threads[ev.ThreadID()]
	if !ok {
		c.mu.Unlock()
		return
	}
	delta := ""
	deltaItemID := ""
	emit := false
	refresh := false

	dropSuggest := false
	sampleTurnID := ""
	sampleOK := false
	if m.Method == "turn/started" || m.Method == "thread/closed" || m.Method == "thread/archived" || m.Method == "thread/reverted" || item.Type == "userMessage" && !strings.HasPrefix(item.ClientID, prompts.RefusalID) {
		t.plan.stop()
		t.plan = nil
		dropSuggest = true
	}
	switch m.Method {
	case "thread/status/changed":
		t.status = ev.Status().SessionStatus()
		if t.status == proto.StatusWorking || t.status == proto.StatusBlocked {
			t.archived = false
			t.interrupted = false
			if !t.startingPersonaTurn && (t.personaTurn == "" || (t.turn != "" && t.turn != t.personaTurn)) {
				t.externalTurn = true
			}
		} else {
			if t.archived && t.status == proto.StatusDone {
				t.status = proto.StatusIdle
			}
			t.externalTurn = false
			t.personaTurn = ""
			t.startingPersonaTurn = false
		}
		refresh = true
	case "thread/archived":
		t.permissions.Invalidate()
		t.ended = cmp.Or(t.turn, t.ended)
		t.status, t.turn = proto.StatusIdle, ""
		t.resetLiveTurn()
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		t.archived, t.archivedAt = true, time.Now()
		emit, refresh = true, true
	case "thread/unarchived":
		t.archived = false
		refresh = true
	case "thread/closed":
		t.permissions.Invalidate()
		t.ended = cmp.Or(t.turn, t.ended)
		t.status, t.turn = proto.StatusDone, ""
		t.resetLiveTurn()
		if t.archived {
			t.status = proto.StatusIdle
		}
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		emit, refresh = true, true
	case "thread/name/updated":
		if ev.ThreadName() != nil && *ev.ThreadName() != "" {
			t.title = *ev.ThreadName()
		}
		refresh = true
	case "thread/queue/changed":
		refresh = true
		c.refreshQueueLocked(t)
	case "turn/plan/updated":
		if !ChecklistTurn(ev.TurnID(), t.turn, t.ended) || !t.checklist.Update(json.RawMessage(m.Params)) {
			c.mu.Unlock()
			return
		}
		refresh = true
	case "thread/reverted":
		c.pool.history.Invalidate(c.spec.Home)
		t.checklist = Checklist{}
		t.failure, t.failureKind, t.interrupted = "", "", false
		t.resetLiveTurn()
		emit, refresh = true, true
	case "turn/started":
		t.archived = false
		t.interrupted = false
		t.turn = ev.TurnObjID()
		t.status = proto.StatusWorking
		if t.startingPersonaTurn || (ev.TurnObjID() != "" && ev.TurnObjID() == t.personaTurn) {
			t.externalTurn = false
			if ev.TurnObjID() != "" {
				t.personaTurn = ev.TurnObjID()
			}
		} else {
			t.externalTurn = true
		}
		t.failure, t.failureKind = "", ""
		t.resetLiveTurn()
		emit = true
	case "turn/completed":
		// A turn that began before Persona joined (a resume started with its message, #5598) never had its
		// turn/started here: with no turn known, this is its end, or its live text would stay on the hub.
		if ShouldCompleteTurn(t.turn, t.ended, ev.TurnObjID()) {
			if p := t.plan; p != nil && p.turn == ev.TurnObjID() && p.cancel == nil {
				if ev.TurnStatus() == "completed" {
					ctx, cancel := context.WithCancel(c.ctx)
					p.cancel = cancel
					go c.confirmPlan(ctx, t, p)
				} else {
					t.plan = nil
				}
			}
			t.turn = ""
			t.ended = ev.TurnObjID()
			t.status = proto.StatusDone
			t.externalTurn = false
			t.personaTurn = ""
			t.startingPersonaTurn = false
			outcome := ResolveTurnCompletion(ev.TurnStatus(), ev.TurnError())
			t.failure, t.failureKind, t.interrupted = outcome.Failure(), outcome.FailureKind(), outcome.Interrupted()
			t.resetLiveTurn()
			emit = true
			refresh = true
			if ev.TurnStatus() == "completed" && t.failure == "" && !t.interrupted {
				sampleTurnID = ev.TurnObjID()
				sampleOK = true
			}
		}
	case "item/started":
		if item.Type == "fileChange" {
			var paths []string
			for _, ch := range item.Changes {
				paths = append(paths, ch.Path)
			}
			t.files[item.ID] = paths
		}
		if EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			if item.Type == "agentMessage" || item.Type == "plan" {
				if item.Type == "agentMessage" && item.ID != "" && t.completedLiveItems[item.ID] {
					break
				}
				if t.liveItemID != "" && t.liveItemID != item.ID {
					t.markLiveItemCompleted(t.liveItemID)
				}
				t.partial = ""
				t.buffer = nil
				t.liveStreaming = true
				t.liveKind = item.Type
				t.livePhase = item.Phase
				t.liveTurnID = cmp.Or(ev.TurnID(), t.turn)
				t.priorTools = nil
				t.lastDelta = time.Time{}
				if item.Type == "agentMessage" {
					t.liveItemID = item.ID
				} else {
					t.liveItemID = ""
				}
				emit = true
				refresh = true
			} else if ItemClearsLiveText(item.Type) {
				if item.ID != "" {
					if t.startedTools == nil {
						t.startedTools = map[string]bool{}
					}
					t.startedTools[item.ID] = true
				}
				if !t.liveStreaming && t.partial != "" && t.livePhase != "final_answer" &&
					(t.liveTurnID == "" || ev.TurnID() == "" || ev.TurnID() == t.liveTurnID) {
					// A subsequent turn item after a completed commentary means that message is no longer live;
					// clear the remembered delta without disturbing actively streaming or final_answer messages.
					t.clearLivePreview()
					emit = true
				}
			}
		}
	case "item/agentMessage/delta", "item/plan/delta":
		if !EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			break
		}
		kind := "agentMessage"
		itemID := ev.ItemID()
		if m.Method == "item/plan/delta" {
			kind = "plan"
			itemID = ""
		}
		if kind == "agentMessage" && itemID != "" && t.completedLiveItems[itemID] {
			break
		}
		startedFresh := false
		if t.liveStreaming {
			if t.liveKind != "" && t.liveKind != kind {
				break
			}
			if kind == "agentMessage" && t.liveItemID != "" && itemID != "" && itemID != t.liveItemID {
				break
			}
			if kind == "agentMessage" && t.liveItemID == "" && itemID != "" {
				t.liveItemID = itemID
			}
		} else {
			if kind == "agentMessage" && t.partial != "" && t.liveItemID != "" && itemID != "" && itemID == t.liveItemID {
				break
			}
			startedFresh = t.partial != ""
			t.buffer = nil
			t.liveStreaming = true
			t.liveKind = kind
			t.livePhase = ""
			t.liveTurnID = cmp.Or(ev.TurnID(), t.turn)
			t.liveItemID = itemID
			t.priorTools = nil
		}
		if t.buffer == nil {
			t.buffer = &strings.Builder{}
		}
		t.buffer.WriteString(ev.Delta())
		t.partial = t.buffer.String()
		delta = t.partial
		if kind == "agentMessage" {
			deltaItemID = t.liveItemID
		}
		emit = startedFresh || time.Since(t.lastDelta) >= 80*time.Millisecond
		if emit {
			t.lastDelta = time.Now()
		}
	case "thread/settings/updated": // the thread's settings changed: on the computer, or from here (codex_effort.go)
		t.model, t.effort = t.permissions.ApplyRemote(ev.Settings(), t.model)
		if tier := transcript.CodexServiceTier(ev.Settings().ServiceTier()); tier != "" {
			t.serviceTier = tier
			t.serviceTierRevision++
		}
	case "item/completed":
		if t.joined && !t.provisional && t.parent == "" && item.Type == "plan" && item.ID != "" && strings.TrimSpace(item.Text) != "" {
			key := "plan:" + t.id + ":" + item.ID
			if !c.finished[key] {
				c.finished[key] = true
				t.plan.stop()
				phonePlan := !t.externalTurn && (t.personaTurn != "" || t.startingPersonaTurn || c.release.Reserved(t.id))
				t.plan = &remotePlan{
					item:      item.ID,
					turn:      cmp.Or(ev.TurnID(), t.turn),
					text:      item.Text,
					phoneTurn: phonePlan,
					exitEpoch: c.pool.exits.Epoch(t.publicID),
				}
			}
		}
		delete(t.files, item.ID)
		refresh = true
		if EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			if item.Type == "agentMessage" || item.Type == "plan" {
				if item.Type == "agentMessage" && item.ID != "" && t.completedLiveItems[item.ID] {
					break
				}
				if t.liveStreaming {
					if t.liveKind != "" && t.liveKind != item.Type {
						break
					}
					if item.Type == "agentMessage" && t.liveItemID != "" && item.ID != "" && item.ID != t.liveItemID {
						break
					}
				}
				resolvedID := ""
				if item.Type == "agentMessage" {
					resolvedID = cmp.Or(item.ID, t.liveItemID)
					t.markLiveItemCompleted(resolvedID)
				}
				t.partial = item.Text
				t.buffer = nil
				t.liveStreaming = false
				t.liveKind = item.Type
				t.livePhase = cmp.Or(item.Phase, t.livePhase)
				t.liveTurnID = cmp.Or(ev.TurnID(), t.turn)
				t.priorTools = maps.Clone(t.startedTools)
				if item.Type == "agentMessage" && item.Text != "" {
					t.liveItemID = resolvedID
					deltaItemID = t.liveItemID
				} else {
					t.liveItemID = ""
					t.livePhase = ""
					t.priorTools = nil
				}
				delta = t.partial
				emit = true
			} else if ItemClearsLiveText(item.Type) {
				wasPrior := item.ID != "" && t.priorTools[item.ID]
				if item.ID != "" {
					delete(t.startedTools, item.ID)
					delete(t.priorTools, item.ID)
				}
				if !t.liveStreaming && t.partial != "" && t.livePhase != "final_answer" && !wasPrior &&
					(t.liveTurnID == "" || ev.TurnID() == "" || ev.TurnID() == t.liveTurnID) {
					t.clearLivePreview()
					emit = true
				}
			}
		}
	}
	switch m.Method {
	case "thread/closed", "thread/archived":
		t.queueClosed = true
		t.queueEpoch = new(byte)
		c.queues.Forget(t.publicID)
	case "thread/started", "thread/unarchived", "turn/started":
		t.queueClosed = false
	}
	t.revision++
	c.threads[ev.ThreadID()] = t
	c.mu.Unlock()
	if dropSuggest {
		c.pool.suggestions.DropNative(t.publicID)
	}
	if sampleOK {
		c.maybeSampleThread(t, sampleTurnID, true)
	}
	if refresh {
		c.refreshWG.Add(1)
		go func() {
			defer c.refreshWG.Done()
			if m.Method == "thread/reverted" {
				_ = c.refresh()
			}
			c.pool.updates.Reload(t.publicID)
		}()
	}
	if emit {
		c.pool.updates.Delta(t.publicID, delta, deltaItemID)
	}
	if ShouldNotifyMethod(m.Method) {
		c.pool.Notify()
	}
	if (m.Method == "turn/completed" || m.Method == "thread/status/changed") && c.pool.ExitedIdle(t.publicID, t) && c.threadIdle(t) {
		c.enqueueBackgroundReleases([]string{t.publicID})
	}
}

func (t *Thread) clearLivePreview() {
	t.partial, t.liveItemID, t.liveTurnID, t.liveKind, t.livePhase, t.liveStreaming = "", "", "", "", "", false
	t.buffer = nil
	t.priorTools = nil
}

func (t *Thread) resetLiveTurn() {
	t.clearLivePreview()
	t.startedTools = nil
	t.completedLiveItems = nil
}

func (t *Thread) markLiveItemCompleted(id string) {
	if id == "" {
		return
	}
	if t.completedLiveItems == nil {
		t.completedLiveItems = map[string]bool{}
	}
	t.completedLiveItems[id] = true
}

func (c *Remote) maybeSampleThread(t Thread, turnID string, turnOK bool) {
	if !turnOK || t.id == "" || t.publicID == "" || turnID == "" || t.parent != "" || t.archived || t.provisional || !t.joined || t.plan != nil || c.pool.exits.IsExited(t.publicID) {
		return
	}
	c.mu.Lock()
	wire, unsupported, hasAsk := c.wire, c.sampleUnsupported, false
	for _, a := range c.asks {
		if a.thread == t.id {
			hasAsk = true
			break
		}
	}
	c.mu.Unlock()
	if wire == nil || unsupported || hasAsk {
		return
	}
	c.pool.suggestions.Sample(t.publicID, wire, t.id, turnID,
		func() { c.mu.Lock(); c.sampleUnsupported = true; c.mu.Unlock() },
		func() bool {
			c.mu.Lock()
			cur, ok := c.threads[t.id]
			c.mu.Unlock()
			return ok && cur.turn == "" && cur.ended == turnID && cur.status != proto.StatusWorking && cur.status != proto.StatusBlocked && cur.failure == "" && !cur.interrupted && cur.plan == nil
		})
}

type SampleWire interface {
	CallWithID(context.Context, string, any, any, func(int64)) error
}

type Suggestions interface {
	DropNative(string)
	Sample(string, SampleWire, string, string, func(), func() bool)
}

type SessionUpdates interface {
	Delta(session, text, item string)
	Reload(string)
	Soon()
}
