package syncsucc

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extension"
)

// ChannelMentionsFrom resolves the accepts_mentions_from trust list declared by the current holder of channelID.
//
// Only the built-in tenure may use the composition-root declaration supplied as builtin. Every other state fails
// closed with no names: an extension tenure must name a non-empty extension that the saved owner rule
// (MayRegister) accepts against the verified installed registry, and that package must actually contribute the
// channel. An unreadable tenure, an unknown owner, an empty extension id, an unverified/Remote package, a missing
// manifest or a package that does not contribute channelID all yield nil.
func (r Rule) ChannelMentionsFrom(ctx context.Context, store any, channelID string, reg *extension.Registry,
	builtin func(channelID string) []string) []string {
	decl, reserved := r.declared("channel", channelID)
	if !reserved {
		if builtin != nil {
			return builtin(channelID)
		}
		return nil
	}
	held, err := SavedOwner(ctx, store, decl.Capability)
	if err != nil {
		return nil
	}
	switch held.Owner {
	case capabilitywire.OwnerBuiltin:
		if builtin != nil {
			return builtin(channelID)
		}
		return nil
	case capabilitywire.OwnerExtension:
		if held.Extension == "" {
			return nil
		}
		extID := string(held.Extension)
		if !r.MayRegister("channel", channelID, extID, held, reg) {
			return nil
		}
		p := reg.SnapshotExact(extID)
		if p == nil || p.Manifest == nil {
			return nil
		}
		for _, item := range p.Manifest.Channels() {
			if item.ID == channelID {
				return slices.Clone(item.AcceptsMentionsFrom)
			}
		}
		return nil
	default:
		// An unknown owner value must never fall back to the built-in trust list.
		return nil
	}
}
