package logicalhistory

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Retained input keeps the machine and native session of the segment that refused it. This index maps those physical
// keys back to the public logical root without guessing between same-named roots.
type retainedInputRootIndex struct {
	rows        []db.LogicalConversation
	index       map[[2]string]*db.LogicalConversation
	aliases     func(string) []string
	sameMachine func(string, string) bool
	// bySession lists every live root that uses the id as its public or a segment session. The physical index keeps
	// only one pointer per (machine, session), which is not enough to reject same-id collisions. A nil map means the
	// ownership set was not precomputed and resolve scans rows.
	bySession map[string][]*db.LogicalConversation
}

func (c *Component) retainedInputRootIndex(useLastGood bool) (*retainedInputRootIndex, error) {
	if _, ok := c.host.Store().(LogicalConversationStore); !ok {
		return nil, nil
	}
	rows, index, err := c.ReadLogicalIndex(useLastGood, true)
	if err != nil {
		return nil, err
	}
	physical := c.PhysicalDevices()
	bySession := map[string][]*db.LogicalConversation{}
	for i := range rows {
		conv := &rows[i]
		if conv.Deleted {
			continue
		}
		seen := map[string]bool{conv.SessionID: true}
		bySession[conv.SessionID] = append(bySession[conv.SessionID], conv)
		for _, seg := range conv.Segments {
			if seg.SessionID == "" || seen[seg.SessionID] {
				continue
			}
			seen[seg.SessionID] = true
			bySession[seg.SessionID] = append(bySession[seg.SessionID], conv)
		}
	}
	return &retainedInputRootIndex{
		rows:      rows,
		index:     index,
		bySession: bySession,
		aliases: func(machine string) []string {
			return conversationhistory.PhysicalAliases(physical, machine)
		},
		sameMachine: func(a, b string) bool {
			return conversationhistory.SamePhysicalMachine(physical, a, b)
		},
	}, nil
}

// ErrRetainedInputRootAmbiguous fails closed when more than one live root owns the queried id or alias.
var ErrRetainedInputRootAmbiguous = errors.New("retained input root is ambiguous")

// ErrRetainedInputRootDeleted prevents a delivery path from treating a known deleted root as an ordinary session.
var ErrRetainedInputRootDeleted = errors.New("retained input root is deleted")

// resolve accepts a physical (machine, session) pair, a public root id on one of its machines, or (with an empty
// machine) a session id that identifies exactly one logical conversation. It retains the legacy stale-public fallback
// for display; owner actions and delivery use resolveOwner below. Every root using the session id is checked, not only
// the single pointer held by the physical index, so same-id collisions fail closed.
func (ix *retainedInputRootIndex) resolve(machine, session string) (*db.LogicalConversation, error) {
	return ix.resolveMode(machine, session, true, false)
}

// resolveOwner is the fail-closed action/delivery form. An unrelated machine never inherits a public root id, and
// ambiguity or a deleted root is an error rather than "no logical conversation".
func (ix *retainedInputRootIndex) resolveOwner(machine, session string) (*db.LogicalConversation, error) {
	return ix.resolveMode(machine, session, false, true)
}

func (ix *retainedInputRootIndex) resolveMode(machine, session string, allowStalePublic, strict bool) (*db.LogicalConversation, error) {
	if ix == nil || session == "" {
		return nil, nil
	}
	if machine != "" && ix.aliases != nil {
		if _, err := conversationhistory.IndexLookup(ix.index, ix.aliases)(machine, session); err != nil {
			return nil, err
		}
	}
	var candidates []*db.LogicalConversation
	if ix.bySession != nil {
		candidates = ix.bySession[session]
	} else {
		candidates = make([]*db.LogicalConversation, 0, len(ix.rows))
		for i := range ix.rows {
			candidates = append(candidates, &ix.rows[i])
		}
	}
	var found *db.LogicalConversation
	deletedMatch := false
	for _, c := range candidates {
		matches := false
		if machine != "" {
			matches = ix.machineHasSession(c, machine, session)
		} else {
			matches = rootHasSession(c, session)
		}
		if c.Deleted {
			deletedMatch = deletedMatch || matches
			continue
		}
		if !matches {
			continue
		}
		if found != nil && (found.MachineID != c.MachineID || found.SessionID != c.SessionID) {
			if strict {
				return nil, ErrRetainedInputRootAmbiguous
			}
			return nil, nil
		}
		found = c
	}
	if found != nil {
		return found, nil
	}
	if machine == "" {
		if strict && deletedMatch {
			return nil, ErrRetainedInputRootDeleted
		}
		return nil, nil
	}
	if allowStalePublic {
		// A very old record may name the public session but a computer that no longer appears in the durable segment
		// list. The public id alone is enough only while it names exactly one live root.
		var root *db.LogicalConversation
		for _, c := range candidates {
			if c.Deleted || c.SessionID != session {
				continue
			}
			if root != nil && root.MachineID != c.MachineID {
				return nil, nil
			}
			root = c
		}
		if root != nil {
			return root, nil
		}
	}
	if strict && deletedMatch {
		return nil, ErrRetainedInputRootDeleted
	}
	return nil, nil
}

func rootHasSession(c *db.LogicalConversation, session string) bool {
	if c.SessionID == session {
		return true
	}
	return slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool { return seg.SessionID == session })
}

func (ix *retainedInputRootIndex) sameMachineID(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if ix.sameMachine != nil {
		return ix.sameMachine(a, b)
	}
	return a == b
}

// machineBelongs says whether machine is the root or one of its segment computers.
func (ix *retainedInputRootIndex) machineBelongs(c *db.LogicalConversation, machine string) bool {
	if ix.sameMachineID(machine, c.MachineID) {
		return true
	}
	return slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
		return ix.sameMachineID(machine, seg.MachineID)
	})
}

// machineHasSession matches a public root id on any of the root's computers, or a segment id only with that segment's
// own machine. Testing machine and session membership independently for a segment id would combine two unrelated
// segments of the same root and can claim a pair the conversation does not own.
func (ix *retainedInputRootIndex) machineHasSession(c *db.LogicalConversation, machine, session string) bool {
	if c.SessionID == session && ix.machineBelongs(c, machine) {
		return true
	}
	return slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
		return seg.SessionID == session && ix.sameMachineID(machine, seg.MachineID)
	})
}

// PhysicalLogicalIndex resolves a physical session against an already loaded root/segment index using the physical
// machine aliases. All readers share the same fail-closed ambiguity rule.
func (c *Component) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	physical := c.PhysicalDevices()
	return conversationhistory.IndexLookup(index, func(id string) []string {
		return conversationhistory.PhysicalAliases(physical, id)
	})(machine, session)
}

// RetainedInputRoot resolves a kept or held record for display. A last-good index keeps the bubbles visible during a
// transient store read failure.
func (c *Component) RetainedInputRoot(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	ix, err := c.retainedInputRootIndex(true)
	if err != nil || ix == nil {
		return nil, err
	}
	return ix.resolve(machine, session)
}

// LogicalInputConversation is the undelivered component's fail-closed resolver for Retry and Delete. Actions do not
// use a stale last-good index: an unreadable or ambiguous mapping must not act on a same-named record elsewhere.
func (c *Component) LogicalInputConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	ix, err := c.retainedInputRootIndex(false)
	if err != nil || ix == nil {
		return nil, err
	}
	if machine != "" {
		if store, ok := c.host.Store().(LogicalConversationStore); ok {
			for _, alias := range conversationhistory.PhysicalAliases(c.PhysicalDevices(), machine) {
				conv, err := store.LogicalConversation(ctx, alias, session)
				if err != nil {
					return nil, err
				}
				if conv != nil && conv.Deleted {
					return nil, ErrRetainedInputRootDeleted
				}
			}
		}
	}
	return ix.resolveOwner(machine, session)
}
