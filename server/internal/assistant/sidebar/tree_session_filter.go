package sidebar

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// SessionChangeFilter suppresses redundant direction-tree invalidations when a
// machine's session list changes only in non-tree fields (such as streaming Rev,
// LastText, ContextTokens, or UpdatedAt while working).
type SessionChangeFilter struct {
	mu      sync.Mutex
	digests map[string]sessionListDigest
}

type sessionListDigest struct {
	count int
	xor   uint64
	sum   uint64
}

// Changed updates the recorded tree-relevant digest for machine and reports
// whether the direction tree should be invalidated. An empty list always clears
// the cached digest and returns true so offline/omitted-list notifications stay
// conservative.
func (f *SessionChangeFilter) Changed(machine string, list []proto.Session) bool {
	if f == nil || machine == "" {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(list) == 0 {
		delete(f.digests, machine)
		return true
	}
	next := digestTreeSessions(list)
	if f.digests == nil {
		f.digests = map[string]sessionListDigest{}
	}
	prev, ok := f.digests[machine]
	f.digests[machine] = next
	return !ok || prev != next
}

// Reset clears all recorded machine digests.
func (f *SessionChangeFilter) Reset() {
	if f == nil {
		return
	}
	f.mu.Lock()
	clear(f.digests)
	f.mu.Unlock()
}

func digestTreeSessions(list []proto.Session) sessionListDigest {
	out := sessionListDigest{count: len(list)}
	for i := range list {
		h := hashTreeSession(&list[i])
		out.xor ^= h
		out.sum += h
	}
	return out
}

const (
	fnvOffset64 = 14695981039346656037
	fnvPrime64  = 1099511628211
)

func hashTreeSession(s *proto.Session) uint64 {
	var h uint64 = fnvOffset64
	h = fnvStr(h, s.SessionID)
	h = fnvStr(h, s.ParentSessionID)
	h = fnvStr(h, s.RootSessionID)
	h = fnvStr(h, s.MachineID)
	h = fnvStr(h, s.Agent)
	h = fnvStr(h, s.Launcher)
	h = fnvStr(h, s.Title)
	h = fnvStr(h, s.State)
	h = fnvStr(h, s.Status)
	h = fnvStr(h, s.Cwd)
	h = fnvStr(h, s.WorkspaceCwd)
	h = fnvStr(h, s.RepoRoot)
	h = fnvStr(h, s.Worktree)
	h = fnvStr(h, s.Branch)
	h = fnvStr(h, s.Space)
	h = fnvStr(h, s.Origin)
	h = fnvStr(h, s.OriginRef)
	h = fnvStr(h, s.TurnError)
	h = fnvStr(h, s.TurnErrorKind)
	h = fnvStr(h, s.TurnErrorCode)
	h = fnvStr(h, s.Asks)
	h = fnvBool(h, s.Assistant)
	h = fnvBool(h, s.Archived)
	h = fnvBool(h, s.IsDeleted())
	h = fnvBool(h, s.IsSubagent)
	h = fnvBool(h, s.Starting)
	h = fnvBool(h, s.Quiet)
	h = fnvBool(h, s.BackgroundWorking)
	h = fnvBool(h, s.BackgroundWaiting)
	h = fnvBool(h, s.AwaitsReply)
	h = fnvBool(h, s.UnseenResult)
	h = fnvBool(h, s.LogicalPlaceholder)
	if !s.StateSince.IsZero() {
		h = fnvU64(h, uint64(s.StateSince.UnixNano()))
	}
	h = fnvU64(h, uint64(len(s.Subagents)))
	for i := range s.Subagents {
		h = fnvStr(h, s.Subagents[i].ID)
		h = fnvBool(h, s.Subagents[i].Running)
	}
	// Working sessions advance UpdatedAt on streaming output without altering tree
	// placement or stuck deadlines; non-working sessions include UpdatedAt (second
	// precision) so finished turns and stuck-age transitions invalidate immediately.
	if s.State != proto.StateWorking && s.Status != proto.StatusWorking && !s.UpdatedAt.IsZero() {
		h = fnvU64(h, uint64(s.UpdatedAt.Unix()))
	}
	// Mix final bits (splitmix64 finalizer) so XOR/sum aggregation stays uniform.
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

func fnvStr(h uint64, s string) uint64 {
	h = fnvU64(h, uint64(len(s)))
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

func fnvBool(h uint64, v bool) uint64 {
	if v {
		h ^= 1
	} else {
		h ^= 2
	}
	return h * fnvPrime64
}

func fnvU64(h, v uint64) uint64 {
	for range 8 {
		h ^= v & 0xff
		h *= fnvPrime64
		v >>= 8
	}
	return h
}
