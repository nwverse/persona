package updateprogram

import (
	"path"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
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
	LocalSlot bool
	Deploying bool
	Sessions  []proto.Session
	Archived  []proto.Session
}

// BusyFleet is one consistent card snapshot plus the current machine activities.
type BusyFleet = busyFleet

type busyFleet struct {
	Machines []MachineActivity
	Cards    []proto.Interaction
	Lang     i18n.Lang
}

// ActivityBusy reports work the Hub may interrupt, including uncertain
// sessions but excluding those hosted independently of its connection.
func ActivityBusy(f BusyFleet) []BusyItem {
	cards := UnwaitedCards(f.Cards)
	var out []BusyItem
	for _, m := range f.Machines {
		if m.Deploying {
			out = append(out, BusyItem{MachineID: m.ID, Machine: m.Name, Title: updateText(f.Lang, "busy_redeploying"), Code: BusyMachineRedeploying})
		}
		out = m.appendBlockers(out, cards, f.Lang)
	}
	return out
}

// ActivitySwitchBlockers projects the refusing machine's session rows while the caller holds the machine lock.
// The card discount and title fallback are shared with the restart blocker projection.
func ActivitySwitchBlockers(device, name string, rows []proto.Session, cards map[[2]string][2]int, lang i18n.Lang) []BusyItem {
	return (MachineActivity{ID: device, Name: name, Sessions: rows}).appendBlockers(nil, cards, lang)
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
	Busy         func() []BusyItem
}

// VerifyIdleOf checks the computers whose manager is asked. Only the final check reserves admission.
func VerifyIdleOf[T comparable](until time.Time, f IdleFleet[T], asked func(owner string) bool, reserve bool) error {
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
	return CheckIdleRoster(until, roster, f.Source, func() error { return BusyRefusal(f.Busy()) }, reserve)
}
