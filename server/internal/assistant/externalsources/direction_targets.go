package externalsources

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A binding to a direction is kept by the id the direction keeps (#52733), and named outside by the conversation that
// leads it now. A to-do's and a watch's id is the same inside and out.

// boundTo is the target a caller names, as a binding keeps it.
func (c *Component) boundTo(ctx context.Context, kind assistantwire.ExternalTargetKind, id assistantwire.ExternalTargetID) (assistantwire.ExternalTargetID, error) {
	if kind != assistantwire.ExternalTargetDirection || id == "" {
		return id, nil
	}
	ids, err := c.identities(ctx)
	return assistantwire.ExternalTargetID(ids.Fixed(string(id))), err
}

// shownTarget is boundTo undone.
func shownTarget(ids supervisionstore.Identities, kind assistantwire.ExternalTargetKind, id assistantwire.ExternalTargetID) assistantwire.ExternalTargetID {
	if kind != assistantwire.ExternalTargetDirection || id == "" {
		return id
	}
	lead, _ := ids.Filed(string(id))
	return assistantwire.ExternalTargetID(lead)
}

// leadOf is the conversation that leads the direction a binding keeps; empty when none does any more.
func (c *Component) leadOf(ctx context.Context, id string) (string, error) {
	ids, err := c.identities(ctx)
	if err != nil {
		return "", err
	}
	lead, _ := ids.Filed(id)
	return lead, nil
}

func (c *Component) identities(ctx context.Context) (supervisionstore.Identities, error) {
	return supervisionstore.ReadIdentities(ctx, c.host.Store())
}

// named puts the conversations that lead them in place of the directions among rows, for an answer. The seats are read
// once, and only for a direction; unread, there is no answer: the stored id would pass for a conversation.
func named[T any](ctx context.Context, c *Component, rows []T, target func(*T) (assistantwire.ExternalTargetKind, *assistantwire.ExternalTargetID)) error {
	var ids supervisionstore.Identities
	read := false
	for i := range rows {
		kind, id := target(&rows[i])
		if kind != assistantwire.ExternalTargetDirection || *id == "" {
			continue
		}
		if !read {
			var err error
			if ids, err = c.identities(ctx); err != nil {
				return err
			}
			read = true
		}
		*id = shownTarget(ids, kind, *id)
	}
	return nil
}

// identitiesOf are read for a change that binds or frees a direction, and for no other: seats that cannot be read stand in
// no one else's way.
func (c *Component) identitiesOf(ctx context.Context, kind assistantwire.ExternalTargetKind, before any) (supervisionstore.Identities, error) {
	b, _ := before.(*assistantwire.ExternalBinding)
	if kind != assistantwire.ExternalTargetDirection && (b == nil || b.TargetKind != assistantwire.ExternalTargetDirection) {
		return supervisionstore.Identities{}, nil
	}
	return c.identities(ctx)
}

// told is a change's binding, before or after it, as its card and its answer tell it. ids were read before the change.
func told(ids supervisionstore.Identities, change any) any {
	var b assistantwire.ExternalBinding
	switch v := change.(type) {
	case assistantwire.ExternalBinding:
		b = v
	case *assistantwire.ExternalBinding:
		if v == nil {
			return change
		}
		b = *v
	default:
		return change
	}
	b.TargetID = shownTarget(ids, b.TargetKind, b.TargetID)
	return b
}

func bindingTarget(b *assistantwire.ExternalBinding) (assistantwire.ExternalTargetKind, *assistantwire.ExternalTargetID) {
	return b.TargetKind, &b.TargetID
}

func matchTarget(m *assistantwire.ExternalBindingMatch) (assistantwire.ExternalTargetKind, *assistantwire.ExternalTargetID) {
	return m.TargetKind, &m.TargetID
}
