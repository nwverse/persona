//persona:layer library

// Package truth projects scoped, answerable waits for recovery and handoffs.
package truth

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type Host interface {
	ReadWaits(context.Context, *Projection)
}

// A zero projection is unknown. Only Read can certify a completed scan.
type Projection struct {
	cards   []prompts.RecoveryEntry
	ids     map[string]bool
	missing []string
	scanned bool
}

func Read(ctx context.Context, h Host) Projection {
	p := Projection{ids: map[string]bool{}}
	h.ReadWaits(ctx, &p)
	if ctx.Err() != nil {
		p.Missing("timeout")
	}
	p.scanned = true
	return p
}

func (p *Projection) Missing(source string) {
	if !slices.Contains(p.missing, source) {
		p.missing = append(p.missing, source)
	}
}

func (p Projection) Complete() bool { return p.scanned && len(p.missing) == 0 }
func (p Projection) Apply(d *prompts.CompactRecovery) {
	d.Waits = p.cards
	d.Unknown = strings.Join(p.missing, ", ")
	if !p.scanned {
		d.Unknown = "snapshot"
	}
}

func (p *Projection) add(id, kind string) {
	p.ids[id] = true
	p.cards = append(p.cards, prompts.RecoveryEntry{Source: id, Text: kind})
}
func (p *Projection) Ask(id string)      { p.add(id, "ask") }
func (p *Projection) Plan(id string)     { p.add(id, "plan_start") }
func (p *Projection) Approval(id string) { p.add(id, "approval") }
func (p *Projection) Acceptance(id string, decision, briefing bool) {
	switch {
	case briefing:
		p.add(id, "decision_can_wait")
	case decision:
		p.add(id, "decision")
	default:
		p.add(id, "user_check")
	}
}
func (p *Projection) A2A(id, state string) {
	if state == "input_required" || state == "auth_required" {
		p.add(id, "a2a_input")
	}
}
func Pending(c proto.Session) bool {
	return c.State == proto.StateNeedsYou || c.PendingInteractions > 0
}
func (p *Projection) Worker(id string, c proto.Session, awaiting, unread bool) {
	if Pending(c) || awaiting || unread && (c.AwaitsReply || c.Work != nil && c.Work.Phase == proto.WorkBlocked && c.Work.On == proto.WaitUser) {
		p.add(id, "worker_interaction")
	}
}
