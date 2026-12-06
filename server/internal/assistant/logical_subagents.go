package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

const logicalSubagentSep = "@"

// logicalSubagentWatch is the physical session a logical subagent watch or follow is bound to on the node, with the
// client's session.watch params so a rebind can replay the watch on the active segment.
type logicalSubagentWatch struct {
	machine string
	session string
	params  json.RawMessage
}

// bindLogicalSubagent records target under key in m and returns the previous binding when it pointed at another
// physical session, so the caller releases that superseded node watch or follow instead of leaking it.
func (s *Service) bindLogicalSubagent(m *map[[2]string]logicalSubagentWatch, key [2]string, target logicalSubagentWatch) (logicalSubagentWatch, bool) {
	s.logical.mu.Lock()
	defer s.logical.mu.Unlock()
	if *m == nil {
		*m = map[[2]string]logicalSubagentWatch{}
	}
	prev, had := (*m)[key]
	(*m)[key] = target
	return prev, had && (prev.machine != target.machine || prev.session != target.session)
}

func splitLogicalSubagent(id string) (parent, agent string, ok bool) {
	parent, agent, ok = strings.Cut(id, logicalSubagentSep)
	if !ok || parent == "" || agent == "" || strings.ContainsAny(agent, "/.\\") {
		return "", "", false
	}
	return parent, agent, true
}

func subagentAgentID(sub proto.Subagent) string {
	if _, agent, ok := splitLogicalSubagent(sub.SessionID); ok {
		return agent
	}
	return sub.ID
}

func sessionHasSubagent(subs []proto.Subagent, agent string) bool {
	for _, sub := range subs {
		if subagentAgentID(sub) == agent {
			return true
		}
	}
	return false
}

// projectLogicalSubagents aggregates visible non-cleared segments' subagents onto the public logical session row,
// rewriting each subagent's SessionID from <physical>@<agent> to <logical>@<agent> and projecting ToolUseID for
// segments past ordinal 1 so clients match subagent cards to projected transcript items. Newest segment wins on
// duplicate agent IDs; abandoned, preparing, and pre-clear segments stay excluded.
func projectLogicalSubagents(devs Devices, c *db.LogicalConversation, activeSubs []proto.Subagent) []proto.Subagent {
	if c == nil {
		return activeSubs
	}
	segs := historySegments(c, false)
	if len(segs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []proto.Subagent
	contributors := 0
	for i := len(segs) - 1; i >= 0; i-- {
		seg := segs[i]
		var subs []proto.Subagent
		if seg.State == "active" {
			subs = activeSubs
		} else if devs != nil {
			if segRow, ok := devs.Session(seg.MachineID, seg.SessionID); ok {
				subs = segRow.Subagents
			}
		}
		if len(subs) == 0 {
			continue
		}
		added := 0
		for _, sub := range subs {
			agent := subagentAgentID(sub)
			if agent == "" || seen[agent] {
				continue
			}
			seen[agent] = true
			cp := sub
			cp.SessionID = c.SessionID + logicalSubagentSep + agent
			if cp.ToolUseID != "" {
				cp.ToolUseID = seg.ItemID(cp.ToolUseID)
			}
			out = append(out, cp)
			added++
		}
		if added > 0 {
			contributors++
		}
	}
	if len(out) == 0 {
		return nil
	}
	if contributors > 1 {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Running != out[j].Running {
				return out[i].Running
			}
			return out[i].StartedAt.After(out[j].StartedAt)
		})
	}
	return out
}

func isLogicalSubagentReadMethod(method string) bool {
	switch method {
	case DeviceSessionItems, "session.item", "session.image", "session.visualization",
		proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		return true
	default:
		return false
	}
}

func isSubagentNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if isMissingTranscriptErr(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "subagent ") && strings.Contains(msg, " not found")
}

// logicalSubagentSegments returns visible non-cleared segments ordered newest-to-oldest, with the newest segment
// whose live/offline row currently lists agent promoted to the front.
func (s *Service) logicalSubagentSegments(c *db.LogicalConversation, agent string) []conversationlog.Segment {
	segs := historySegments(c, false)
	if len(segs) == 0 {
		return nil
	}
	ordered := make([]conversationlog.Segment, 0, len(segs))
	for i := len(segs) - 1; i >= 0; i-- {
		ordered = append(ordered, segs[i])
	}
	if physical := s.physicalDevices(); physical != nil {
		for i, seg := range ordered {
			if row, ok := physical.Session(seg.MachineID, seg.SessionID); ok && sessionHasSubagent(row.Subagents, agent) {
				if i > 0 {
					copy(ordered[1:i+1], ordered[0:i])
					ordered[0] = seg
				}
				break
			}
		}
	}
	return ordered
}

func (s *Service) logicalSubagentCall(ctx context.Context, st logicalConversationStore, machine, method, parent, agent string, p map[string]any) (json.RawMessage, bool, error) {
	c, err := s.physicalLogicalConversation(ctx, st, machine, parent)
	if err != nil {
		return nil, true, err
	}
	if c == nil {
		return nil, false, nil
	}
	if c.Deleted {
		return nil, true, db.ErrConversationDeleted
	}
	if c.MachineID != machine || c.SessionID != parent {
		return nil, true, logicalRefusal(ctx, "private_segment")
	}
	publicID := c.SessionID + logicalSubagentSep + agent
	segs := s.logicalSubagentSegments(c, agent)
	if len(segs) == 0 {
		return nil, true, logicalRefusal(ctx, "unavailable")
	}
	if method == "session.unwatch" {
		s.logical.mu.Lock()
		watched, hadWatch := s.logical.subagentWatches[[2]string{c.MachineID, publicID}]
		delete(s.logical.subagentWatches, [2]string{c.MachineID, publicID})
		s.logical.mu.Unlock()
		targetMachine, targetSession := segs[0].MachineID, segs[0].SessionID
		if hadWatch {
			targetMachine, targetSession = watched.machine, watched.session
		}
		physical := maps.Clone(p)
		physical["session_id"] = targetSession + logicalSubagentSep + agent
		out, err := s.logicalPhysical(readOnlyPhysical(ctx), targetMachine, method, physical)
		if err != nil {
			return nil, true, err
		}
		return publicLogicalSubagentReply(out, c, agent), true, nil
	}
	if !isLogicalSubagentReadMethod(method) && method != "session.watch" {
		return nil, true, logicalRefusal(ctx, "unavailable")
	}
	var firstErr error
	for _, seg := range segs {
		physical := maps.Clone(p)
		physical["session_id"] = seg.SessionID + logicalSubagentSep + agent
		out, err := s.logicalPhysical(readOnlyPhysical(ctx), seg.MachineID, method, physical)
		if err == nil {
			if method == "session.watch" {
				params, _ := json.Marshal(p)
				prev, superseded := s.bindLogicalSubagent(&s.logical.subagentWatches, [2]string{c.MachineID, publicID}, logicalSubagentWatch{
					machine: seg.MachineID,
					session: seg.SessionID,
					params:  params,
				})
				if superseded {
					_, _ = s.logicalPhysical(readOnlyPhysical(ctx), prev.machine, "session.unwatch", map[string]any{"session_id": prev.session + logicalSubagentSep + agent})
				}
			}
			return publicLogicalSubagentReply(out, c, agent), true, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !isSubagentNotFoundErr(err) {
			return nil, true, err
		}
	}
	return nil, true, firstErr
}

func (s *Service) logicalSubagentFollow(ctx context.Context, st logicalConversationStore, physical Devices, machine, parent, agent string, on bool) error {
	c, err := s.physicalLogicalConversation(ctx, st, machine, parent)
	if err != nil {
		return err
	}
	if c == nil {
		return physical.Follow(ctx, machine, parent+logicalSubagentSep+agent, on)
	}
	if c.Deleted {
		return db.ErrConversationDeleted
	}
	if c.MachineID != machine || c.SessionID != parent {
		return logicalRefusal(ctx, "private_segment")
	}
	segs := s.logicalSubagentSegments(c, agent)
	if len(segs) == 0 {
		return logicalRefusal(ctx, "unavailable")
	}
	publicID := c.SessionID + logicalSubagentSep + agent
	if !on {
		s.logical.mu.Lock()
		watched, hadWatch := s.logical.subagentFollows[[2]string{c.MachineID, publicID}]
		delete(s.logical.subagentFollows, [2]string{c.MachineID, publicID})
		s.logical.mu.Unlock()
		if hadWatch {
			return physical.Follow(ctx, watched.machine, watched.session+logicalSubagentSep+agent, false)
		}
		return physical.Follow(ctx, segs[0].MachineID, segs[0].SessionID+logicalSubagentSep+agent, false)
	}
	var firstErr error
	for _, seg := range segs {
		err := physical.Follow(ctx, seg.MachineID, seg.SessionID+logicalSubagentSep+agent, true)
		if err == nil {
			prev, superseded := s.bindLogicalSubagent(&s.logical.subagentFollows, [2]string{c.MachineID, publicID}, logicalSubagentWatch{
				machine: seg.MachineID,
				session: seg.SessionID,
			})
			if superseded {
				_ = physical.Follow(ctx, prev.machine, prev.session+logicalSubagentSep+agent, false)
			}
			return nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !isSubagentNotFoundErr(err) {
			return err
		}
	}
	return firstErr
}

func (s *Service) logicalSubagentEvent(st logicalConversationStore, machine, event string, raw json.RawMessage, parent, agent string, p map[string]json.RawMessage) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := s.physicalLogicalConversation(ctx, st, machine, parent)
	if err != nil {
		return false
	}
	if c == nil {
		return s.nodeEvent(machine, event, raw)
	}
	if c.Deleted {
		return false
	}
	segs := historySegments(c, false)
	idx := -1
	for i, seg := range segs {
		if s.physicalSameMachine(seg.MachineID, machine) && seg.SessionID == parent {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	publicID := c.SessionID + logicalSubagentSep + agent
	s.logical.mu.Lock()
	watched, hasWatch := s.logical.subagentWatches[[2]string{c.MachineID, publicID}]
	if !hasWatch {
		watched, hasWatch = s.logical.subagentFollows[[2]string{c.MachineID, publicID}]
	}
	s.logical.mu.Unlock()
	if hasWatch && (!s.physicalSameMachine(watched.machine, machine) || watched.session != parent) {
		return false
	}
	if !hasWatch {
		if physical := s.physicalDevices(); physical != nil {
			for j := len(segs) - 1; j > idx; j-- {
				if row, ok := physical.Session(segs[j].MachineID, segs[j].SessionID); ok && sessionHasSubagent(row.Subagents, agent) {
					return false
				}
			}
		}
	}
	p["session_id"], _ = json.Marshal(publicID)
	if _, ok := p["machine_id"]; ok {
		p["machine_id"], _ = json.Marshal(c.MachineID)
	}
	projected, err := json.Marshal(p)
	if err != nil {
		return false
	}
	if s.nodeEvent(c.MachineID, event, projected) {
		s.hub.Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: c.MachineID, Event: event, Params: projected})
	}
	return false
}

// logicalSubagentRebind moves c's logical subagent watches and follows off segments that are no longer active,
// as logicalRebind does for the parent watch: it releases the node watch or follow on the old physical session and
// replays it on the active segment. A binding the active segment refuses is dropped, so the subagent's events
// route by the newest segment that lists it instead of staying pinned to a retired one.
func (s *Service) logicalSubagentRebind(ctx context.Context, c *db.LogicalConversation, active conversationlog.Segment) {
	prefix := c.SessionID + logicalSubagentSep
	stale := func(m map[[2]string]logicalSubagentWatch) map[[2]string]logicalSubagentWatch {
		out := map[[2]string]logicalSubagentWatch{}
		for key, w := range m {
			if key[0] == c.MachineID && strings.HasPrefix(key[1], prefix) && (w.machine != active.MachineID || w.session != active.SessionID) {
				out[key] = w
			}
		}
		return out
	}
	s.logical.mu.Lock()
	watches, follows := stale(s.logical.subagentWatches), stale(s.logical.subagentFollows)
	s.logical.mu.Unlock()
	rebound := func(bindings *map[[2]string]logicalSubagentWatch, key [2]string, old logicalSubagentWatch, ok bool) {
		s.logical.mu.Lock()
		defer s.logical.mu.Unlock()
		m := *bindings
		if cur, found := m[key]; !found || cur.machine != old.machine || cur.session != old.session {
			return
		}
		if ok {
			m[key] = logicalSubagentWatch{machine: active.MachineID, session: active.SessionID, params: old.params}
		} else {
			delete(m, key)
		}
	}
	for key, w := range watches {
		agent := strings.TrimPrefix(key[1], prefix)
		_, _ = s.logicalPhysical(switchProtocolPhysical(ctx, 0), w.machine, "session.unwatch", map[string]any{"session_id": w.session + logicalSubagentSep + agent})
		p := map[string]any{}
		_ = json.Unmarshal(w.params, &p)
		p["session_id"] = active.SessionID + logicalSubagentSep + agent
		p["since_seq"] = 0
		delete(p, "history")
		_, err := s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), active.MachineID, "session.watch", p)
		rebound(&s.logical.subagentWatches, key, w, err == nil)
	}
	physical := s.physicalDevices()
	if physical == nil {
		return
	}
	for key, w := range follows {
		agent := strings.TrimPrefix(key[1], prefix)
		_ = physical.Follow(ctx, w.machine, w.session+logicalSubagentSep+agent, false)
		err := physical.Follow(ctx, active.MachineID, active.SessionID+logicalSubagentSep+agent, true)
		rebound(&s.logical.subagentFollows, key, w, err == nil)
	}
}

func publicLogicalSubagentReply(raw json.RawMessage, c *db.LogicalConversation, agent string) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	changed := false
	if _, ok := obj["session_id"]; ok {
		obj["session_id"], _ = json.Marshal(c.SessionID + logicalSubagentSep + agent)
		changed = true
	}
	if _, ok := obj["machine_id"]; ok {
		obj["machine_id"], _ = json.Marshal(c.MachineID)
		changed = true
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
