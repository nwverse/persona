package fleetinventory

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// RecentStartTTL bounds how long a newly started conversation stays overlaid when
	// the node's full sessions.list has not reported it yet.
	RecentStartTTL = 5 * time.Minute
	// recentStartCap bounds the number of retained started conversations in memory.
	recentStartCap = 128
)

type recentStartKey struct {
	machine string
	session string
}

type recentStartEntry struct {
	row       proto.Session
	expiresAt time.Time
}

// RecentStarts retains newly started conversations and coding Agent sessions in memory
// for a short TTL so GET /api/v1/assistant, agents_list, agent_read, and fleet.sessions
// include them even while a node's sessions.list lags or is incomplete. Real node rows
// always take precedence and clear the temporary entry.
type RecentStarts struct {
	mu  sync.Mutex
	by  map[recentStartKey]recentStartEntry
	ttl time.Duration
	ver atomic.Uint64
}

// Version returns a monotonic counter advanced on every mutation to RecentStarts.
func (r *RecentStarts) Version() uint64 {
	if r == nil {
		return 0
	}
	return r.ver.Load() + 1
}

// NextExpiry returns the earliest expiration time among retained entries, or zero
// when no recent starts are active.
func (r *RecentStarts) NextExpiry() time.Time {
	if r == nil {
		return time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var earliest time.Time
	for _, e := range r.by {
		if earliest.IsZero() || e.expiresAt.Before(earliest) {
			earliest = e.expiresAt
		}
	}
	return earliest
}

// Record stores a newly started assistant conversation for machine until ttl elapses
// or the node lists it. Non-assistant rows are ignored; callers recording work Agent
// starts use RecordSession.
func (r *RecentStarts) Record(machine string, row proto.Session, now time.Time) {
	if !row.Assistant {
		return
	}
	r.RecordSession(machine, row, now)
}

// RecordSession stores any newly started non-deleted session (assistant conversation
// or coding Agent) for machine until ttl elapses, the node lists it (including by
// alias), or it is explicitly forgotten.
func (r *RecentStarts) RecordSession(machine string, row proto.Session, now time.Time) {
	if r == nil || machine == "" || row.SessionID == "" || row.IsDeleted() {
		return
	}
	row.MachineID = machine
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl := r.ttl
	if ttl <= 0 {
		ttl = RecentStartTTL
	}
	if r.by == nil {
		r.by = map[recentStartKey]recentStartEntry{}
	}
	r.pruneLocked(now)
	k := recentStartKey{machine: machine, session: row.SessionID}
	if _, exists := r.by[k]; !exists && len(r.by) >= recentStartCap {
		r.evictOldestLocked()
	}
	r.by[k] = recentStartEntry{row: row, expiresAt: now.Add(ttl)}
	r.ver.Add(1)
}

// Lookup returns a non-expired newly started conversation for machine and sid,
// matching either the primary SessionID or a unique session alias.
func (r *RecentStarts) Lookup(machine, sid string, now time.Time, sameMachine func(string, string) bool) (proto.Session, bool) {
	if r == nil || machine == "" || sid == "" {
		return proto.Session{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.by) == 0 {
		return proto.Session{}, false
	}
	r.pruneLocked(now)
	var aliasRow proto.Session
	aliasMatches := 0
	for k, e := range r.by {
		if k.machine != machine && (sameMachine == nil || !sameMachine(k.machine, machine)) {
			continue
		}
		if k.session == sid || e.row.SessionID == sid {
			row := e.row
			row.MachineID = machine
			return row, true
		}
		if proto.SessionNamesID(e.row, sid) {
			aliasRow = e.row
			aliasMatches++
		}
	}
	if aliasMatches == 1 {
		aliasRow.MachineID = machine
		return aliasRow, true
	}
	return proto.Session{}, false
}

// Forget removes any retained session for machine matching sid by primary ID or alias.
// An optional sameMachine predicate matches canonical/aliased machine IDs.
func (r *RecentStarts) Forget(machine, sid string, sameMachine ...func(string, string) bool) {
	if r == nil || sid == "" {
		return
	}
	var matchMachine func(string, string) bool
	if len(sameMachine) > 0 {
		matchMachine = sameMachine[0]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.by {
		if machine != "" && k.machine != machine && (matchMachine == nil || !matchMachine(k.machine, machine)) {
			continue
		}
		if k.session == sid || proto.SessionNamesID(e.row, sid) {
			delete(r.by, k)
			r.ver.Add(1)
		}
	}
}

// Merge appends any non-expired newly started rows for machine that are absent from
// list, and drops entries that are now present in list (by primary ID or alias on
// either side). When sameMachine is nil, exact machine string equality is used.
func (r *RecentStarts) Merge(machine string, list []proto.Session, now time.Time, sameMachine func(string, string) bool) []proto.Session {
	if r == nil || machine == "" {
		return list
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.by) == 0 {
		return list
	}
	r.pruneLocked(now)
	if len(r.by) == 0 {
		return list
	}
	listed := make(map[string]bool, len(list))
	for i := range list {
		listed[list[i].SessionID] = true
		for _, alias := range list[i].Aliases() {
			if alias != "" {
				listed[alias] = true
			}
		}
	}
	var add []proto.Session
	for k, e := range r.by {
		match := k.machine == machine
		if !match && sameMachine != nil {
			match = sameMachine(k.machine, machine)
		}
		if !match {
			continue
		}
		alreadyListed := listed[k.session] || (e.row.SessionID != "" && listed[e.row.SessionID])
		if !alreadyListed {
			for _, alias := range e.row.Aliases() {
				if alias != "" && listed[alias] {
					alreadyListed = true
					break
				}
			}
		}
		if alreadyListed {
			delete(r.by, k)
			r.ver.Add(1)
			continue
		}
		row := e.row
		row.MachineID = machine
		add = append(add, row)
	}
	if len(add) == 0 {
		return list
	}
	slices.SortFunc(add, func(a, b proto.Session) int {
		if a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.SessionID < b.SessionID {
				return -1
			}
			if a.SessionID > b.SessionID {
				return 1
			}
			return 0
		}
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		return 1
	})
	return append(list, add...)
}

func (r *RecentStarts) pruneLocked(now time.Time) {
	for k, e := range r.by {
		if !e.expiresAt.After(now) {
			delete(r.by, k)
			r.ver.Add(1)
		}
	}
}

func (r *RecentStarts) evictOldestLocked() {
	var oldestKey recentStartKey
	var oldest time.Time
	first := true
	for k, e := range r.by {
		if first || e.expiresAt.Before(oldest) {
			oldestKey, oldest, first = k, e.expiresAt, false
		}
	}
	if !first {
		delete(r.by, oldestKey)
	}
}
