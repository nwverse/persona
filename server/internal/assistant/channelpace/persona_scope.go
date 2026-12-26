package channelpace

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

const ownershipPendingCap = 256

// OwnershipHost is the narrow effect port used to verify whether an interaction's session
// was started by Persona and to deliver delayed ownership updates without duplicating cards.
type OwnershipHost interface {
	Canonical(machine string) string
	SameMachine(a, b string) bool
	ReadNodeSession(machine, session string) (startedByPersona, found, failed bool)
	HasSubagentLaunch(ctx context.Context, machine, session string) bool
	ReadCustodyLaunch(ctx context.Context, machine, session string) (found, hasResolvedLaunch bool, origin string)
	ReadStartOrigin(ctx context.Context, machine, session string) (found, byStart, visitor, machineMatches bool)
	StartingAssistant(machine, session string) bool
	NodeOwnedFallback(machine, session string) bool
	PersonaCardsActive(ctx context.Context) bool
	ObserveSessionsOwned(machine string, sessions []proto.Session) []proto.Interaction
	TakeOwnershipSession(machine, session string) []proto.Interaction
	ReannounceLark(ix proto.Interaction)
}

// PersonaStarted reports whether ix belongs to a session verified as started by Persona.
// Unverified sessions, missing identifiers, store/node read failures, backfilled origins,
// visitor conversations, and manual todo-only custody links fail closed (false).
func PersonaStarted(ctx context.Context, h OwnershipHost, ix proto.Interaction) bool {
	if h == nil || ix.MachineID == "" || ix.SessionID == "" {
		return false
	}
	machine := h.Canonical(ix.MachineID)
	if started, found, failed := h.ReadNodeSession(ix.MachineID, ix.SessionID); !failed {
		if found {
			if started {
				return true
			}
		} else if h.NodeOwnedFallback(machine, ix.SessionID) {
			return true
		}
	}
	if h.HasSubagentLaunch(ctx, machine, ix.SessionID) {
		return true
	}
	if found, hasResolved, origin := h.ReadCustodyLaunch(ctx, machine, ix.SessionID); found && (hasResolved || (origin != "" && origin != "todo")) {
		return true
	}
	if found, byStart, visitor, matches := h.ReadStartOrigin(ctx, ix.MachineID, ix.SessionID); found && byStart && !visitor && matches {
		return true
	}
	return h.StartingAssistant(machine, ix.SessionID)
}

// RecheckOwnershipSessions updates the node-reported ownership snapshot for machine and,
// when persona_cards is active, reannounces any still-pending interactions whose session
// just became verified as started by Persona.
func RecheckOwnershipSessions(ctx context.Context, h OwnershipHost, machine string, sessions []proto.Session) {
	if h == nil || machine == "" {
		return
	}
	candidates := h.ObserveSessionsOwned(machine, sessions)
	if len(candidates) == 0 || !h.PersonaCardsActive(ctx) {
		return
	}
	for _, ix := range candidates {
		h.ReannounceLark(ix)
	}
}

// RecheckOwnershipSession reannounces any still-pending interactions for machine/session
// after a manager launch record is written while persona_cards is active.
func RecheckOwnershipSession(ctx context.Context, h OwnershipHost, machine, session string) {
	if h == nil || machine == "" || session == "" || !h.PersonaCardsActive(ctx) {
		return
	}
	for _, ix := range h.TakeOwnershipSession(machine, session) {
		h.ReannounceLark(ix)
	}
}

func (l *Ledger) recordOwnershipCandidate(ix proto.Interaction) {
	if ix.ID == "" {
		return
	}
	if ix.Private || ix.MachineID == "" || ix.SessionID == "" {
		delete(l.ownershipPending, ix.ID)
		return
	}
	if l.ownershipPending == nil {
		l.ownershipPending = map[string]proto.Interaction{}
	}
	if _, exists := l.ownershipPending[ix.ID]; !exists && len(l.ownershipPending) >= ownershipPendingCap {
		var oldestID string
		first := true
		for id, cur := range l.ownershipPending {
			if first || cur.CreatedAt.Before(l.ownershipPending[oldestID].CreatedAt) ||
				(cur.CreatedAt.Equal(l.ownershipPending[oldestID].CreatedAt) && id < oldestID) {
				oldestID, first = id, false
			}
		}
		if !first {
			delete(l.ownershipPending, oldestID)
		}
	}
	l.ownershipPending[ix.ID] = ix
}

func sameOwnershipOccurrence(a, b proto.Interaction) bool {
	return a.CreatedAt.IsZero() || b.CreatedAt.IsZero() || a.CreatedAt.Equal(b.CreatedAt)
}

func (l *Ledger) clearOwnershipCandidate(ix proto.Interaction) {
	if cur, ok := l.ownershipPending[ix.ID]; ok && sameOwnershipOccurrence(cur, ix) {
		delete(l.ownershipPending, ix.ID)
	}
}

func (l *Ledger) pruneOwnershipPendingBySnapshot(interactions []proto.Interaction) {
	if len(l.ownershipPending) == 0 {
		return
	}
	live := make(map[string]proto.Interaction, len(interactions))
	for _, ix := range interactions {
		live[ix.ID] = ix
	}
	for id, cur := range l.ownershipPending {
		got, ok := live[id]
		if !ok || !sameOwnershipOccurrence(cur, got) {
			delete(l.ownershipPending, id)
		}
	}
}

// UpdateNodeOwned replaces canonMachine's latest node-reported StartedByPersona=true session set.
func (l *Ledger) UpdateNodeOwned(canonMachine string, sessions []proto.Session) {
	if canonMachine == "" {
		return
	}
	var owned map[string]struct{}
	for i := range sessions {
		if sessions[i].SessionID != "" && sessions[i].StartedByPersona {
			if owned == nil {
				owned = map[string]struct{}{}
			}
			owned[sessions[i].SessionID] = struct{}{}
		}
	}
	if len(owned) == 0 {
		delete(l.nodeOwned, canonMachine)
		return
	}
	if l.nodeOwned == nil {
		l.nodeOwned = map[string]map[string]struct{}{}
	}
	l.nodeOwned[canonMachine] = owned
}

// NodeOwned reports whether canonMachine's latest session snapshot listed session with StartedByPersona=true.
func (l *Ledger) NodeOwned(canonMachine, session string) bool {
	if canonMachine == "" || session == "" {
		return false
	}
	_, ok := l.nodeOwned[canonMachine][session]
	return ok
}

// TakeOwnershipCandidatesForSessions pops announced non-private interactions whose session
// is marked StartedByPersona=true in sessions on machine, sorted deterministically.
func (l *Ledger) TakeOwnershipCandidatesForSessions(machine string, sessions []proto.Session, sameMachine func(string, string) bool) []proto.Interaction {
	if len(l.ownershipPending) == 0 || machine == "" || len(sessions) == 0 {
		return nil
	}
	var owned map[string]struct{}
	for i := range sessions {
		if sessions[i].SessionID != "" && sessions[i].StartedByPersona {
			if owned == nil {
				owned = map[string]struct{}{}
			}
			owned[sessions[i].SessionID] = struct{}{}
		}
	}
	if len(owned) == 0 {
		return nil
	}
	var out []proto.Interaction
	for id, ix := range l.ownershipPending {
		if _, ok := owned[ix.SessionID]; !ok {
			continue
		}
		if ix.MachineID != machine && (sameMachine == nil || !sameMachine(ix.MachineID, machine)) {
			continue
		}
		delete(l.ownershipPending, id)
		if !ix.Private && !l.EndedFor(ix) {
			out = append(out, ix)
		}
	}
	sortOwnershipCandidates(out)
	return out
}

// TakeOwnershipCandidatesForSession pops announced non-private interactions for machine/session.
func (l *Ledger) TakeOwnershipCandidatesForSession(machine, session string, sameMachine func(string, string) bool) []proto.Interaction {
	if len(l.ownershipPending) == 0 || machine == "" || session == "" {
		return nil
	}
	var out []proto.Interaction
	for id, ix := range l.ownershipPending {
		if ix.SessionID != session {
			continue
		}
		if ix.MachineID != machine && (sameMachine == nil || !sameMachine(ix.MachineID, machine)) {
			continue
		}
		delete(l.ownershipPending, id)
		if !ix.Private && !l.EndedFor(ix) {
			out = append(out, ix)
		}
	}
	sortOwnershipCandidates(out)
	return out
}

func sortOwnershipCandidates(out []proto.Interaction) {
	slices.SortFunc(out, func(a, b proto.Interaction) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

// BuildAskRoute computes where ix's Feishu card goes from the active Feishu channel runs.
func BuildAskRoute(runs []channel.Run, ix proto.Interaction, targetAgent string, isMain bool, runExt func(*channel.Run, string) string, runExts func(*channel.Run, ...string) map[string]string) assistantwire.AskRoute {
	var out assistantwire.AskRoute
	for i := range runs {
		r := runs[i]
		if r.ReceiptPending {
			continue
		}
		if r.MachineID == ix.MachineID && r.SessionID == ix.SessionID {
			out.Driven = true
			break
		}
		if ix.SessionID == "" && r.TargetKind != targetAgent && r.MachineID == ix.MachineID {
			out.Driven = true
			break
		}
	}
	private, topic := InteractionRuns(runs, ix, runExt, runExts)
	if private != nil {
		out.Private = &assistantwire.AskRun{ReplyTo: private.ReplyTo}
	}
	if topic != nil {
		out.Topic = &assistantwire.AskRun{ReplyTo: topic.ReplyTo}
		if ext := runExts(topic, "chat", "thread"); ext["chat"] != "" && ext["thread"] != "" {
			out.Topic.To = assistantwire.ChannelTarget{ChatID: ext["chat"], InThread: true}
		}
	}
	out.Main = isMain
	return out
}

// InteractionRuns selects the latest private-chat and topic runs matching ix,
// suppressing topic placement while a /read run is active on the conversation.
func InteractionRuns(runs []channel.Run, ix proto.Interaction, runExt func(*channel.Run, string) string, runExts func(*channel.Run, ...string) map[string]string) (private, topic *channel.Run) {
	read := false
	for i := range runs {
		r := runs[i]
		if r.ReceiptPending || r.MachineID != ix.MachineID || r.SessionID != ix.SessionID {
			continue
		}
		if runExt(&r, assistantwire.FeishuReadChatKey) != "" {
			read = true
			continue
		}
		if ext := runExts(&r, "chat", "thread"); ext["chat"] == "" || ext["thread"] == "" {
			if private == nil || !r.Started.Before(private.Started) {
				private = &r
			}
		} else if topic == nil || !r.Started.Before(topic.Started) {
			topic = &r
		}
	}
	if read {
		topic = nil
	}
	return private, topic
}

// PendingQuestion summarizes what a pending interaction waits for in one trimmed line.
func PendingQuestion(ix proto.Interaction, questionSummary func(proto.Interaction) string, planTitle func(string) string, toolName func(proto.Interaction) string, oneLine func(string) string) string {
	switch ix.Kind {
	case proto.IxQuestion:
		return strings.TrimSpace(questionSummary(ix))
	case proto.IxPlan:
		return strings.TrimSpace(planTitle(ix.Plan))
	case proto.IxPermission:
		return strings.TrimSpace(toolName(ix) + " " + oneLine(ix.Summary))
	}
	return strings.TrimSpace(oneLine(ix.Summary))
}
