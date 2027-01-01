package updateprogram

import (
	"path"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MachineActivity is the restart-relevant state of one machine, captured under its own lock. Sessions and Archived
// are the manager's immutable published lists; the checker never holds a Hub or machine lock during node RPCs.
type MachineActivity = machineActivity

type machineActivity struct {
	ID        string
	Name      string
	Info      proto.NodeInfo
	Local     bool
	Offline   bool // not connected, and not expected back from a restart of the hub or its manager
	Deploying bool
	Sessions  []proto.Session
	Archived  []proto.Session
}

// restartCuts: replacing the front process, which restarts the hub and nothing on the computer, can cut work there. A
// resident node (nodeproto.NodeResume, which only it announces) keeps its sessions for the next connection. Any other
// node ends with its connection, so an offline computer has none, unless one is being installed there over that
// connection. A computer that does not say counts as one that is cut.
func (m machineActivity) restartCuts() bool {
	return !slices.Contains(m.Info.Capabilities, nodeproto.NodeResume) && (!m.Offline || m.Deploying)
}

// BusyFleet is one consistent card snapshot plus the current machine activities.
type BusyFleet = busyFleet

type busyFleet struct {
	Machines  []MachineActivity
	Cards     []proto.Interaction
	LocalSlot bool
	HubOnly   bool
	Lang      i18n.Lang
}

// ActivityBusy is what a restart would interrupt: any conversation working or waiting for the user (the assistant's
// and every agent's), and a machine being redeployed. A conversation whose only cards are the assistant's ask_user
// asked without waiting or persistent exact owner-action proposals is not (#7392, #30725): no turn waits on them,
// and they outlive a restart (the manager claims them back from its record), so such a card does not hold the update back.
func ActivityBusy(f BusyFleet) []BusyItem {
	cards := UnwaitedCards(f.Cards)
	var out []BusyItem
	for _, m := range f.Machines {
		if m.Deploying {
			out = append(out, BusyItem{MachineID: m.ID, Machine: m.Name, Title: updateText(f.Lang, "busy_redeploying"), Code: BusyMachineRedeploying})
		}
		out = AppendBlockers(out, m.ID, m.Name, m.Info, m.Local, f.LocalSlot, f.HubOnly,
			m.Sessions, m.Archived, cards, agentTitle)
	}
	return out
}

// ActivitySwitchBlockers projects the refusing machine's session rows while the caller holds the machine lock.
// The card discount and title fallback are shared with the restart blocker projection.
func ActivitySwitchBlockers(device, name string, rows []proto.Session, cards map[[2]string][2]int, lang i18n.Lang) []BusyItem {
	return AppendSwitchBlockers(nil, device, name, rows, cards, func(s proto.Session) string {
		if title := agentTitle(s); title != "" {
			return title
		}
		return updateText(lang, "broadcast_busy")
	})
}

// ActivityRefusalBusy merges the already-captured session blockers into the gate-only refusal projection.
func ActivityRefusalBusy(err error, shown []BusyItem, name string, sessions []BusyItem, lang i18n.Lang) []BusyItem {
	if _, _, ok := IdleRefusalParts(err); !ok {
		return nil
	}
	return ProjectIdleRefusal(err, shown, sessions, name, lang)
}

// agentTitle is an agent's title for the update's busy list.
func agentTitle(s proto.Session) string {
	t := transcript.Title(s.Title)
	if t == "" || t == "Claude Code" {
		t = path.Base(s.Cwd)
	}
	return textfmt.Clip(textfmt.OneLine(t), 24)
}

// IdleFleet connects the generic roster check to the Hub's machine type T. Machines returns the current roster in
// stable order; Source captures one machine's connection facts under its lock. Owner and DevicesUp supply the
// authoritative roster-availability distinction.
type IdleFleet[T comparable] = idleFleet[T]

type idleFleet[T comparable] struct {
	Machines     func() []T
	MissingEntry func() (id string, missing bool)
	DevicesOwner func() string
	DevicesUp    func() bool
	Owner        func(T) string
	Source       func(T) IdleSource
	Activity     func(T) MachineActivity
	Fleet        func() BusyFleet
	BuiltinUp    func() bool // the manager that this hub starts is connected and has reported; also true when it starts none
}

// VerifyIdleOf checks the computers whose manager is asked. Only the final check reserves admission.
func VerifyIdleOf[T comparable](f IdleFleet[T], asked func(owner string) bool, reserve bool) error {
	roster := func() ([]T, error) {
		ms := f.Machines()
		if id, missing := f.MissingEntry(); missing {
			return nil, IdleRefusal(id, "missing_from_device_roster")
		}
		if len(ms) == 0 && asked(f.DevicesOwner()) && !f.DevicesUp() {
			return nil, IdleRefusal("", "device_roster_unavailable")
		}
		return slices.DeleteFunc(ms, func(m T) bool { return !asked(f.Owner(m)) }), nil
	}
	return CheckIdleRoster(roster, f.Source, func() error { return BusyRefusal(ActivityBusy(f.Fleet())) }, reserve)
}

// VerifyRefreshIdle is VerifyIdleOf for the replacement of the front process: it asks only the computers where that
// cuts something. Of the managers, the replacement stops only the one the hub starts itself. Any other runs on with its
// computers while the hub is away, so one that is not connected holds nothing up, for however long it stays away.
func VerifyRefreshIdle[T comparable](f IdleFleet[T], reserve bool) error {
	if !f.BuiltinUp() {
		return IdleRefusal("", "device_roster_unavailable") // a computer of its that shows offline may not be
	}
	f.DevicesUp = f.BuiltinUp
	machines, fleet := f.Machines, f.Fleet
	f.Machines = func() []T {
		return slices.DeleteFunc(machines(), func(m T) bool { return !f.Activity(m).restartCuts() })
	}
	f.Fleet = func() BusyFleet {
		cut := fleet()
		cut.Machines = slices.DeleteFunc(cut.Machines, func(m MachineActivity) bool { return !m.restartCuts() })
		return cut
	}
	return VerifyIdleOf(f, func(string) bool { return true }, reserve)
}
