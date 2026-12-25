package sessioncache

import (
	"cmp"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// spaceMemory is how long a workspace that no list shows any more is remembered.
const spaceMemory = 30 * 24 * time.Hour

// SpaceBook knows every computer's workspaces as the last list that showed each of them had it: what it was called and
// which sessions were in it. Pins, mutes and to-do links know a workspace by "machine/name", so one renamed at its
// computer (in herdr, Orca or another host) loses them unless somebody notices: Take does, and CarryOver has them
// carried over.
//
// The zero SpaceBook is empty and ready to use. As JSON it goes to the next hub process.
type SpaceBook struct {
	mu       sync.Mutex
	machines map[string]*bookedMachine
	carried  chan struct{} // closed once the renames handed to CarryOver last are done; nil before any
}

type bookedMachine struct {
	spaces map[spaceKey]*bookedSpace
	at     map[string]*bookedSpace // the workspace of each session the last list had in one
}

// spaceKey is a workspace of a computer. Its id is its host's own, and another host of the computer may use it too.
type spaceKey struct{ kind, id string }

type bookedSpace struct {
	key      spaceKey
	name     string
	sessions []string
	home     bool      // the computer's home space, which has no name people chose
	gone     time.Time // since when no list shows it; zero while the last one did
}

// Take keeps machine's new list and says which of its workspaces were renamed since the last list that showed them, in
// the list's order.
//
// A workspace was renamed when it has another name than it had, a session that was in it still is, and no workspace of
// the list has the old name. Its id alone proves nothing, as a host may give it to another workspace. When another
// workspace has the new name as well it is not said to be renamed: what people chose for this one would be the other
// one's too. A list that does not show the workspace changes nothing: its host may not have answered since the node
// started.
func (b *SpaceBook) Take(machine string, list []proto.Session, now time.Time) []assistantwire.TodoSpaceRenamed {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.machines[machine]
	if m == nil {
		if b.machines == nil {
			b.machines = map[string]*bookedMachine{}
		}
		m = &bookedMachine{spaces: map[spaceKey]*bookedSpace{}}
		b.machines[machine] = m
	}
	if m.holds(list) {
		return nil // as nearly every list
	}
	for key, was := range m.spaces {
		if was.gone.IsZero() {
			was.gone = now // unless the list shows it (below)
		} else if now.Sub(was.gone) > spaceMemory {
			delete(m.spaces, key)
		}
	}
	m.at = make(map[string]*bookedSpace, len(list))
	spaces, names, named := listedSpaces(list)
	var renamed []assistantwire.TodoSpaceRenamed
	for i, s := range spaces {
		for _, id := range s.sessions {
			m.at[id] = s
		}
		if s.home {
			continue
		}
		if was := m.spaces[s.key]; was != nil {
			if slices.Contains(names[i], was.name) {
				s.name = was.name // part of what the node lists is behind: not renamed until nothing has the old name
			}
			if s.name != was.name && named[was.name] == 0 && named[s.name] == 1 &&
				slices.ContainsFunc(s.sessions, func(id string) bool { return slices.Contains(was.sessions, id) }) {
				renamed = append(renamed, assistantwire.TodoSpaceRenamed{MachineID: machine, Old: was.name, New: s.name})
			}
		}
		m.spaces[s.key] = s
	}
	return renamed
}

// inSpace: row says which workspace its session is in. An archived one says which it was in when it was archived.
func inSpace(row *proto.Session) bool {
	return row.SpaceID != "" && row.SpaceName != "" && !row.Archived
}

// holds: every session of list is in the workspace the last list had it in, under the same name, and none is new or gone.
func (m *bookedMachine) holds(list []proto.Session) bool {
	n := 0
	for i := range list { // by index: a range value copies every (large) session it passes
		row := &list[i]
		if !inSpace(row) {
			continue
		}
		s := m.at[row.SessionID]
		if s == nil || s.name != row.SpaceName || s.key.id != row.SpaceID || s.key.kind != row.SpaceKind || s.home != (row.SpaceRole == proto.SessionSpaceHome) {
			return false
		}
		n++
	}
	return n == len(m.at)
}

// listedSpaces are the workspaces list shows, in its order, each with the names its sessions give it (more than one while
// some of them are behind; the first is its name), and how many workspaces go by each name.
func listedSpaces(list []proto.Session) (spaces []*bookedSpace, names [][]string, named map[string]int) {
	at, named := map[spaceKey]int{}, map[string]int{}
	for i := range list {
		row := &list[i]
		if !inSpace(row) {
			continue
		}
		key := spaceKey{row.SpaceKind, row.SpaceID}
		n, ok := at[key]
		if !ok {
			n = len(spaces)
			at[key] = n
			spaces = append(spaces, &bookedSpace{key: key, name: row.SpaceName, home: row.SpaceRole == proto.SessionSpaceHome})
			names = append(names, nil)
		}
		spaces[n].sessions = append(spaces[n].sessions, row.SessionID)
		if !slices.Contains(names[n], row.SpaceName) {
			names[n] = append(names[n], row.SpaceName)
			named[row.SpaceName]++
		}
	}
	return spaces, names, named
}

// CarryOver calls carry for each of renamed, off the caller's goroutine and after those of the calls before. One that
// carry could not do (false) is tried again every so often, tries times in all, and the others wait for it.
func (b *SpaceBook) CarryOver(renamed []assistantwire.TodoSpaceRenamed, carry func(assistantwire.TodoSpaceRenamed) bool, every time.Duration, tries int) {
	if len(renamed) == 0 {
		return
	}
	done := make(chan struct{})
	b.mu.Lock()
	before := b.carried
	b.carried = done
	b.mu.Unlock()
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		for _, r := range renamed {
			for try := 1; !carry(r) && try < tries; try++ {
				time.Sleep(every)
			}
		}
	}()
}

// SpaceNameOf is what workspace id is called by the sessions of list in it, "" when there is none. A runtime session's
// workspace stands for the space it is in (Paseo's project, which Android names that way).
func SpaceNameOf(list []proto.Session, id string) string {
	inWorkspace := ""
	for i := range list {
		if s := &list[i]; s.SpaceName == "" {
			continue
		} else if s.SpaceID == id {
			return s.SpaceName
		} else if inWorkspace == "" && s.SourceKind == "runtime" && s.WorkspaceID == id {
			inWorkspace = s.SpaceName
		}
	}
	return inWorkspace
}

// spaceRecord is a workspace of the book as JSON.
type spaceRecord struct {
	Kind     string    `json:"kind,omitempty"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Sessions []string  `json:"sessions"`
	Gone     time.Time `json:"gone,omitzero"`
}

// MarshalJSON is the book by computer.
func (b *SpaceBook) MarshalJSON() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string][]spaceRecord, len(b.machines))
	for machine, m := range b.machines {
		records := make([]spaceRecord, 0, len(m.spaces))
		for key, s := range m.spaces {
			records = append(records, spaceRecord{Kind: key.kind, ID: key.id, Name: s.name, Sessions: s.sessions, Gone: s.gone})
		}
		slices.SortFunc(records, func(a, b spaceRecord) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID)) })
		out[machine] = records
	}
	return json.Marshal(out)
}

// UnmarshalJSON takes up what MarshalJSON wrote. The book stays as it is when raw does not read.
func (b *SpaceBook) UnmarshalJSON(raw []byte) error {
	var in map[string][]spaceRecord
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	machines := make(map[string]*bookedMachine, len(in))
	for machine, records := range in {
		m := &bookedMachine{spaces: make(map[spaceKey]*bookedSpace, len(records))}
		for _, r := range records {
			key := spaceKey{r.Kind, r.ID}
			m.spaces[key] = &bookedSpace{key: key, name: r.Name, sessions: r.Sessions, gone: r.Gone}
		}
		machines[machine] = m
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.machines = machines
	return nil
}
