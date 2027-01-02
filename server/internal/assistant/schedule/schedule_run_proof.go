package schedule

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// Whether a task's run conversation has been free of the live snapshot (chats, Inbox and other Agents' work) since its
// first turn. The transcript does not show the snapshot, so nothing read later can tell: it is settled when the
// conversation starts and kept by what the save lets a task bind.
//
// A conversation is clean only when its task is one the owner's trust covers (ownerTrusted) for as long as it is bound,
// and its Agent let the hub register it before its first context was read (cleanRoundLauncherAgent). The start
// (startScheduledConversation) and both checks below go by this file alone.

// runProof is what is known of a run conversation.
type runProof struct{ kind uint8 }

var (
	// runUnproven: it may have carried the snapshot, or its Agent cannot be told now. It never starts work by itself.
	runUnproven = runProof{0}
	// runOrdinary: an ordinary conversation, or one whose Agent can prove nothing. It gets the snapshot like any other.
	runOrdinary = runProof{1}
	// runClean: it has never carried the snapshot, and must not get it.
	runClean = runProof{2}
)

// cleanRoundLauncherAgent reports the Agents whose first turn the hub can keep the snapshot from: Claude Code starts
// under an id the hub registered, Codex opens an empty thread (which reads no context) the hub registers before the
// first message. agent is the type, never a launcher's name.
func cleanRoundLauncherAgent(agent string) bool { return agent == "claude" || agent == "codex" }

func agentProof(agent string) runProof {
	switch {
	case agent == "":
		return runUnproven
	case cleanRoundLauncherAgent(agent):
		return runClean
	}
	return runOrdinary
}

// ownerTrusted: the owner attested this prompt and run location, and the hub adds nothing of its own to the prompt.
func (t Task) ownerTrusted() bool { return t.ownerRoundEligible() && ownerConfigTrusted(t) }

// startProofFor is the proof a start of t on agent is to establish. Without the owner's trust the first turn carries
// the snapshot, so a capable Agent's conversation stays unproven.
func (t Task) startProofFor(agent string) runProof {
	proof := agentProof(agent)
	if proof == runClean && !t.ownerTrusted() {
		return runUnproven
	}
	return proof
}

// holds reports whether the node started sess on the Agent the proof was planned for.
func (p runProof) holds(sess proto.Session, agent string) bool {
	return p != runClean || sess.Agent == "" || sess.Agent == agent
}

// boundRunProof is the proof of t's own conversation, as the save keeps it (releaseUnprovenRunsLocked). It asks the
// run computer's launcher for its Agent type, so the schedule must not be locked. This survives a hub restart.
func (c *Component) boundRunProof(ctx context.Context, t Task) runProof {
	if t.RunSessionID == "" || !t.ownerTrusted() {
		return runOrdinary
	}
	m := c.modelsComp()
	if m == nil {
		return runUnproven // fail closed: agent type unknown without models collaborator
	}
	return agentProof(m.LauncherAgent(ctx, t.RunMachineID, t.RunLauncher))
}

// runConversationProof is the proof of session: a task's own conversation, or one its round is starting right now,
// which the Agent reads its first context for before the task owns it.
func (c *Component) runConversationProof(ctx context.Context, machine, session string) runProof {
	if session == "" {
		return runOrdinary
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return runOrdinary
	}
	i := slices.IndexFunc(sc.Tasks, func(t Task) bool {
		return t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine)
	})
	if i >= 0 {
		t := sc.Tasks[i]
		sc.Mu.Unlock()
		return c.boundRunProof(ctx, t)
	}
	defer sc.Mu.Unlock()
	round, live := sc.liveRoundLocked(machine, session, c.scheduleNow())
	if i = sc.IndexLocked(round.Task); !live || round.proof != runClean || i < 0 || !sc.Tasks[i].ownerTrusted() {
		return runOrdinary
	}
	return runClean
}

// OwnerRunCleanConversation reports whether session is the run conversation of a task the owner trusts, proven never
// to have carried the live snapshot.
func (c *Component) OwnerRunCleanConversation(ctx context.Context, machine, session string) bool {
	return c.runConversationProof(ctx, machine, session) == runClean
}

// OwnerRunOmitsSnapshot reports whether session's context must leave the live snapshot out: a clean conversation's,
// and one whose Agent cannot be told right now, which would stop being clean by getting it.
func (c *Component) OwnerRunOmitsSnapshot(ctx context.Context, machine, session string) bool {
	return c.runConversationProof(ctx, machine, session) != runOrdinary
}

// releaseUnprovenRunsLocked lets a task about to be saved as one the owner trusts go of a conversation that may have
// carried the snapshot, so its next run starts a new one. It keeps the conversation the last save already had under the
// same trust, and the one a round just started unless that start was left unproven. Every other way to bind one ends
// here too: trust first given or given to another definition, a source, facts or state note taken away, an earlier
// definition restored. So does another title: the prompts already there carry the old one, and conversationClean takes a
// run prompt under another title for another task's. The execution record stays: it holds no conversation content.
func (sc *Schedule) releaseUnprovenRunsLocked(tasks []Task) {
	byID := func(list []Task, id string) Task {
		if i := slices.IndexFunc(list, func(t Task) bool { return t.ID == id }); i >= 0 {
			return list[i]
		}
		return Task{}
	}
	for _, rounds := range sc.rounds {
		for i, r := range rounds {
			if r.proof == runClean && !byID(tasks, r.Task).ownerTrusted() {
				rounds[i].proof = runUnproven // a context read from now on carries the snapshot
			}
		}
	}
	for i := range tasks {
		t := &tasks[i]
		if t.RunSessionID == "" || !t.ownerTrusted() {
			continue
		}
		saved := byID(sc.persistedTasks, t.ID)
		if saved.RunSessionID == t.RunSessionID {
			if saved.ownerTrusted() && !ownerConfigChanged(saved, *t) && saved.Label() == t.Label() {
				continue
			}
		} else if sc.startProofLocked(*t) != runUnproven {
			continue
		}
		t.RunMachineID, t.RunSessionID, t.RunLauncher = "", "", ""
	}
}

// startProofLocked is what the round that started t's conversation proved of it: nothing when its prompt went out under
// another title than t's.
func (sc *Schedule) startProofLocked(t Task) runProof {
	for _, r := range sc.rounds[RoundKey(t.RunMachineID, t.RunSessionID)] {
		if r.Task == t.ID && r.label == t.Label() {
			return r.proof
		}
	}
	return runUnproven
}
