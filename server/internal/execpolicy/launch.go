package execpolicy

import (
	"maps"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Check applies the same unknown-policy protection to files and commands.
// A launch marker alone can tighten a decision but never authorize a write.
func Check(policy proto.AssistantWriteBoundary, known, protected, vouched bool, home string, roots []string, unknownReason string, check func(writeboundary.Boundary) writeboundary.Decision) writeboundary.Decision {
	if policy.IsZero() && (known || !protected) {
		return writeboundary.Decision{}
	}
	if !known {
		policy.Mode = proto.AssistantWriteEnforce
		roots = nil
	}
	d := check(writeboundary.New(string(policy.Mode), home, roots))
	if !known && (d.Action() == writeboundary.Confirm || d.Action() == writeboundary.Deny) {
		return d.AsDenied().WithReason(unknownReason)
	}
	if vouched && d.Action() == writeboundary.Allow {
		return writeboundary.Decision{}
	}
	return d
}

// LaunchPolicy distinguishes a verified off switch from a missing policy.
func (p Snapshot) LaunchPolicy() (proto.AssistantWriteBoundary, bool, bool) {
	b, _, current := p.Boundary()
	if b.IsZero() {
		return proto.AssistantWriteBoundary{}, current, current
	}
	b.Mode = proto.AssistantWriteEnforce
	if !b.OSSandbox || !current {
		b.WritableRoots = nil
	}
	return b, true, current
}

func KeepSandbox(own, held proto.AssistantWriteBoundary) bool {
	return own.OSSandbox && !held.OSSandbox
}

// Launches retains the protection of processes between connections.
type Launches struct {
	kept map[string]proto.AssistantWriteBoundary
}

func (l *Launches) Keep(id string, b proto.AssistantWriteBoundary) {
	if id == "" || b.IsZero() {
		return
	}
	if l.kept == nil {
		l.kept = make(map[string]proto.AssistantWriteBoundary)
	}
	l.kept[id] = cloneBoundary(b)
}
func (l *Launches) Merge(other Launches) { l.kept = mergeLaunches(l.kept, other.kept) }
func mergeLaunches(into, from map[string]proto.AssistantWriteBoundary) map[string]proto.AssistantWriteBoundary {
	for id, b := range from {
		if _, ok := into[id]; ok {
			continue
		}
		if into == nil {
			into = make(map[string]proto.AssistantWriteBoundary)
		}
		into[id] = b
	}
	return into
}
func (s *PolicyStore) Keep(id string, b proto.AssistantWriteBoundary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := Launches{s.kept}
	l.Keep(id, b)
	s.kept = l.kept
}
func (s *PolicyStore) Launches() Launches {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Launches{maps.Clone(s.kept)}
}
func (s *PolicyStore) Adopt(l *Launches) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept = mergeLaunches(l.kept, s.kept)
	l.kept = nil
}
func (s *PolicyStore) HasLaunch(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.kept[id]
	return ok
}
func (s *PolicyStore) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.kept, id)
}

func (s *PolicyStore) Launch(id string) proto.AssistantWriteBoundary {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, known, current := s.current.LaunchPolicy()
	kept, ok := s.kept[id]
	if !known || (!current && KeepSandbox(kept, b)) {
		return cloneBoundary(kept)
	}
	if ok && current {
		if b.IsZero() {
			delete(s.kept, id)
		} else {
			s.kept[id] = cloneBoundary(b)
		}
	}
	return b
}
