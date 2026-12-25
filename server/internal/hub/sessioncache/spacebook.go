package sessioncache

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// placeMemory is how long a session is remembered in a workspace that no list shows any more.
const placeMemory = 30 * 24 * time.Hour

// SpaceBook knows which workspace each computer's sessions are in, and what that was called, as the last list that showed
// the workspace had it. Pins, mutes and to-do links know a workspace by "machine/name", so one renamed at its computer (in
// herdr, Orca or another host) loses them unless somebody notices: Take does, and CarryOver has them carried over.
//
// The zero SpaceBook is empty and ready to use. As JSON it goes to the next hub process.
type SpaceBook struct {
	mu       sync.Mutex
	machines map[string]*placedSessions
	carried  chan struct{} // closed once the renames handed to CarryOver last are done; nil before any
}

// placedSessions are one computer's, by id.
type placedSessions struct {
	at     map[string]place
	listed int // how many of them the last list has in a workspace; the others' workspaces are not in it
}

// place is a session's workspace. Kind is what the session runs in: a workspace (an ID) can hold sessions of several
// kinds, and two hosts of a computer can use one ID.
type place struct {
	Kind string    `json:"kind,omitempty"`
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Home bool      `json:"home,omitempty"` // the computer's home space, which has no name people chose
	Gone time.Time `json:"gone,omitzero"`  // since when no list shows the workspace; zero while the last one did
}

// placeOf is false for a row that names no workspace, and for an archived one, which says where its session was then.
func placeOf(row *proto.Session) (place, bool) {
	return place{Kind: row.SpaceKind, ID: row.SpaceID, Name: row.SpaceName, Home: row.SpaceRole == proto.SessionSpaceHome},
		row.SpaceID != "" && row.SpaceName != "" && !row.Archived
}

// Take keeps machine's new list and says which of its workspaces were renamed since the last list that showed them, in
// the list's order.
//
// A workspace was renamed when a session is in it, by its id, now as then but under another name, and no workspace of the
// list has the old name. The id alone proves nothing, as a host may give it to another workspace. When another workspace
// has the new name as well it is not said to be renamed: what people chose for this one would be the other one's too. A
// list that does not show the workspace changes nothing: its host may not have answered since the node started.
func (b *SpaceBook) Take(machine string, list []proto.Session, now time.Time) (renamed []assistantwire.TodoSpaceRenamed) {
	b.mu.Lock()
	defer b.mu.Unlock()
	last := b.machines[machine]
	if last == nil {
		last = &placedSessions{}
	} else if last.holds(list) {
		return nil // as nearly every list
	}
	next := placedSessions{at: make(map[string]place, len(list))}
	names, spaces := map[string][]string{}, map[string][]string{} // the names of each workspace, the workspaces of each name
	shown := map[place]bool{}                                     // the workspaces by Kind and ID alone
	for i := range list {                                         // by index: a range value copies every (large) session it passes
		p, ok := placeOf(&list[i])
		if !ok {
			continue
		}
		shown[place{Kind: p.Kind, ID: p.ID}] = true
		if !slices.Contains(names[p.ID], p.Name) {
			names[p.ID], spaces[p.Name] = append(names[p.ID], p.Name), append(spaces[p.Name], p.ID)
		}
	}
	for i := range list {
		id := list[i].SessionID
		p, ok := placeOf(&list[i])
		if !ok {
			continue
		}
		if was := last.at[id]; was.ID == p.ID && was.Kind == p.Kind && was.Name != p.Name && !was.Home && !p.Home {
			r := assistantwire.TodoSpaceRenamed{MachineID: machine, Old: was.Name, New: p.Name}
			if slices.Contains(names[p.ID], was.Name) {
				p.Name = was.Name // part of what the node lists is behind: not renamed until nothing in it has the old name
			} else if len(spaces[r.Old]) == 0 && len(spaces[r.New]) == 1 && !slices.Contains(renamed, r) {
				renamed = append(renamed, r)
			}
		}
		next.at[id] = p
	}
	next.listed = len(next.at)
	for id, was := range last.at {
		if _, listed := next.at[id]; listed || shown[place{Kind: was.Kind, ID: was.ID}] {
			continue // the list says where it is, or that it is not where it was
		}
		if was.Gone.IsZero() {
			was.Gone = now
		}
		if now.Sub(was.Gone) <= placeMemory {
			next.at[id] = was
		}
	}
	if b.machines == nil {
		b.machines = map[string]*placedSessions{}
	}
	b.machines[machine] = &next
	return renamed
}

// holds: list has the sessions of the last one that are in a workspace, each where it was.
func (s *placedSessions) holds(list []proto.Session) bool {
	n := 0
	for i := range list {
		if p, ok := placeOf(&list[i]); ok {
			if s.at[list[i].SessionID] != p {
				return false
			}
			n++
		}
	}
	return n == s.listed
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

// MarshalJSON is each computer's sessions by id, with their places.
func (b *SpaceBook) MarshalJSON() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]map[string]place, len(b.machines))
	for machine, s := range b.machines {
		out[machine] = s.at
	}
	return json.Marshal(out)
}

// UnmarshalJSON takes up what MarshalJSON wrote. The book stays as it is when raw does not read.
func (b *SpaceBook) UnmarshalJSON(raw []byte) error {
	var in map[string]map[string]place
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.machines = make(map[string]*placedSessions, len(in))
	for machine, at := range in {
		b.machines[machine] = &placedSessions{at: at}
	}
	return nil
}
