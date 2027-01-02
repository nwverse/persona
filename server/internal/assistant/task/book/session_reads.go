package book

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func (b *Book) DecisionEntityOwned(todoID, machine, session string, addresses []string, wantLinkedAt time.Time, temp ...time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return DecisionEntityOwned(b.rows, todoID, machine, session, addresses, wantLinkedAt, temp...)
}

func (b *Book) UnattendedHandedOut() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return UnattendedHandedOut(b.rows)
}

func (b *Book) CardCancellation(machine, dispatch, interactionSession string, canonical func(string) string) (bool, string, time.Time) {
	b.mu.RLock()
	todos := SessionTodos(b.rows, dispatch, interactionSession)
	b.mu.RUnlock() // resolving an alias can read the store
	return CardCancellation(todos, machine, dispatch, interactionSession, canonical)
}

// SessionWork is the to-do an agent session works for, whom it reports to and whether it is bound to one.
func (b *Book) SessionWork(machine, session string) (todoID, parent string, bound bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SessionWork(b.rows, b.activeBySession, machine, session)
}

func (b *Book) DispatchCandidates(self, excludePlanID string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return DispatchCandidates(b.rows, self, excludePlanID)
}

func (b *Book) Rerouted(t Todo, at time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return Rerouted(b.rows, t, at)
}

func (b *Book) FeedSessionTodos(want map[[2]string]bool) map[[2]string][]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return FeedSessionTodos(b.rows, want)
}

func (b *Book) TodoTitles() map[string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return TodoTitles(b.rows)
}

func (b *Book) CompletedAgents() []AgentLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return CompletedAgents(b.rows, b.activeBySession)
}

func (b *Book) CompletedLinkCurrent(link AgentLink) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return CompletedLinkCurrent(b.rows, b.activeBySession, link)
}

func (b *Book) SupersededAgents() []AgentLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return DoneSupersededAgents(b.rows, b.activeBySession)
}

func (b *Book) SupersededLinkCurrent(link AgentLink) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SupersededLinkCurrent(b.rows, b.activeBySession, link)
}

func (b *Book) SessionProtection(machine string, sessionIDs []string, excludeID string, sameMachine func(string, string) bool) idleclose.TaskProtection {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SessionProtection(b.rows, b.activeBySession, machine, sessionIDs, excludeID, sameMachine)
}

func (b *Book) ReleasedFromTasks(machine string, sessionIDs []string, sameMachine func(string, string) bool) ([]string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ReleasedFromTasks(b.rows, machine, sessionIDs, sameMachine)
}

// MemoryReclaimTasks checks all session bindings in one snapshot and returns parked tasks for pipeline checks.
func (b *Book) MemoryReclaimTasks(machineID string, ids []string, sameMachine func(string, string) bool) ([]string, bool) {
	var parkedTodoIDs []string
	b.mu.RLock()
	defer b.mu.RUnlock()
	activeIDs := map[string]bool{}
	for k, activeID := range b.activeBySession {
		if activeID != "" && sameMachine(k[0], machineID) && slices.Contains(ids, k[1]) {
			if b.rows[activeID] == nil {
				return nil, false
			}
			activeIDs[activeID] = true
		}
	}
	for id, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		linked := activeIDs[id] || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.Active() && sameMachine(a.MachineID, machineID) && slices.Contains(ids, a.SessionID)
		})
		if !linked {
			continue
		}
		if rolePipelineSummaryHoldsSession(t.RolePipeline, machineID, ids, sameMachine) {
			return nil, false
		}
		// Preserve user_check and any non-parked open task; allow parked idle agents to reclaim under RAM pressure.
		if t.Supervision == nil || t.Supervision.StateOf(*t) != ReviewParked || t.Supervision.Parking() == nil {
			return nil, false
		}
		parkedTodoIDs = append(parkedTodoIDs, id)
	}
	return parkedTodoIDs, true
}

func (b *Book) OrphanInputs() (map[string][]string, []Todo) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OrphanInputs(b.rows)
}

func (b *Book) OpenSpawnedAgents() []AgentLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenSpawnedAgents(b.rows)
}

func (b *Book) SpawnedAgentEligible(link AgentLink) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SpawnedAgentEligible(b.rows, link)
}

func (b *Book) releaseAgentsLocked(t *Todo, stopped taskapp.AgentLinks, at time.Time) {
	for _, a := range stopped {
		for i := range t.Agents {
			if t.Agents[i].MachineID == a.MachineID() && t.Agents[i].SessionID == a.SessionID() && t.Agents[i].ReleasedAt == nil {
				t.Agents[i].ReleasedAt = &at
			}
		}
		if key := [2]string{a.MachineID(), a.SessionID()}; b.activeBySession[key] == t.ID {
			delete(b.activeBySession, key)
		}
	}
}

// undoAutoLinkLocked takes back in memory an automatic link the store did not keep (b.mu held): only while its entry is still the one item made (same LinkedAt, not dismissed). Then the entry goes, also when a hand link to another todo released it meanwhile (#2704), and the agent's active todo with it if that is still item's. One relinked by hand since has another LinkedAt and stays, with its active todo; one the user dismissed stays too (the unlink cleared that already). The links on done todos it released come back while the agent is linked to no todo (#2904): a link by hand since released them in the store as well. True when memory changed.
func (b *Book) undoAutoLinkLocked(item pendingAutoLink, now time.Time) bool {
	key := [2]string{item.machineID, item.sessionID}
	changed := false
	if target, ok := b.rows[item.todoID]; ok {
		kept := target.Agents[:0:0]
		for _, a := range target.Agents {
			if a.MachineID == item.machineID && a.SessionID == item.sessionID && a.LinkedAt.Equal(item.linkedAt) && a.DismissedAt == nil {
				continue
			}
			kept = append(kept, a)
		}
		if len(kept) != len(target.Agents) {
			target.Agents = kept
			target.UpdatedAt = now
			if b.activeBySession[key] == item.todoID {
				delete(b.activeBySession, key)
			}
			changed = true
		}
	}
	if len(item.released) == 0 || b.linkedNow(key) {
		return changed
	}
	for _, id := range item.released {
		t := b.rows[id]
		if t == nil {
			continue
		}
		for i := range t.Agents {
			a := &t.Agents[i]
			if a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil && a.ReleasedAt != nil && a.ReleasedAt.Equal(item.linkedAt) {
				a.ReleasedAt = nil
				t.UpdatedAt = now
				if t.DoneAt == nil { // reopened meanwhile: it works for it again
					b.activeBySession[key] = t.ID
				}
				changed = true
			}
		}
	}
	return changed
}

// linkedNow: the agent has a link that is neither released nor dismissed, on any todo (b.mu held).
func (b *Book) linkedNow(key [2]string) bool {
	for _, t := range b.rows {
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.SessionID == key[1] && a.ReleasedAt == nil && a.DismissedAt == nil {
				return true
			}
		}
	}
	return false
}

// SeeBotmux keeps machine's botmux sessions from its list; offline ones dispatch still.
func (b *Book) SeeBotmux(machine string, sessions []proto.Session, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seeBotmuxLocked(machine, sessions, now)
}

func (b *Book) seeBotmuxLocked(machine string, sessions []proto.Session, now time.Time) {
	seen := botmuxSeen{chats: map[string]string{}, dispatched: map[string]string{}, at: now}
	for _, c := range sessions {
		if c.Chat != "" && c.Status != proto.StatusOffline && c.Status != proto.StatusUnknown {
			seen.chats[c.SessionID] = c.Chat
		}
		for _, topic := range c.Dispatched {
			seen.dispatched[topic] = c.SessionID
		}
	}
	if b.botmux == nil {
		b.botmux = map[string]botmuxSeen{}
	}
	if len(seen.chats) == 0 && len(seen.dispatched) == 0 {
		delete(b.botmux, machine)
		return
	}
	b.botmux[machine] = seen
}

// dispatcherOfLocked is the session that dispatched topic, of the first machine by id that knows it (b.mu held).
func (b *Book) dispatcherOfLocked(topic string) ([2]string, bool) {
	machines := make([]string, 0, len(b.botmux))
	for machine := range b.botmux {
		machines = append(machines, machine)
	}
	sort.Strings(machines)
	for _, machine := range machines {
		if sid, ok := b.botmux[machine].dispatched[topic]; ok {
			return [2]string{machine, sid}, true
		}
	}
	return [2]string{}, false
}

// chatTodosLocked is, by chat, the open todo each online botmux agent there works for (b.mu held): not those it took by
// this rule (they would vote for themselves, and a todo would spread through a chat from one agent), nor those of a
// machine not heard from lately.
func (b *Book) chatTodosLocked(now time.Time) map[string]map[[2]string]string {
	out := map[string]map[[2]string]string{}
	for machine, seen := range b.botmux {
		if now.Sub(seen.at) > botmuxChatStale {
			continue
		}
		for sid, chat := range seen.chats {
			key := [2]string{machine, sid}
			if id := b.activeBySession[key]; id != "" && !b.byChat(id, key) {
				if out[chat] == nil {
					out[chat] = map[[2]string]string{}
				}
				out[chat][key] = id
			}
		}
	}
	return out
}

// byChat: the agent works for todo id because of its chat (source "chat") (b.mu held).
func (b *Book) byChat(id string, key [2]string) bool {
	if t := b.rows[id]; t != nil {
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.SessionID == key[1] && a.ReleasedAt == nil && a.DismissedAt == nil {
				return a.Source == "chat"
			}
		}
	}
	return false
}

// ClosedAgentTask is the latest closed task an agent session carried, ensuring the session read view first.
func (b *Book) ClosedAgentTask(machine, session string) (Todo, bool) {
	defer b.window.Pin()()
	if b.window.EnsureSession(context.Background(), machine, session) != nil {
		return Todo{}, false
	}
	return b.LastClosedTask([2]string{machine, session})
}

// ReadHeaderOnlyLive runs the header-only live-work query used by PR-status wake rechecks. keep receives
// detached rows.
func (b *Book) ReadHeaderOnlyLive(ctx context.Context, keep func(Todo) bool) ([]Todo, error) {
	ctx = records.WithHeaderOnly(records.ForLiveWork(ctx))
	return b.ReadSelected(ctx, nil, keep)
}
