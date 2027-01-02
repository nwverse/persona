package inboxlink

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// Index is the forward index matched against the open tasks it was built from.
type Index struct {
	index *ForwardIndex
	tasks map[string]todobook.Todo
	owner string
}

// NewIndex creates an empty forward index.
func NewIndex() *Index {
	return &Index{index: NewForwardIndex(), tasks: map[string]todobook.Todo{}}
}

// Owner is the assistant owner used to scope mention matching.
func (x *Index) Owner() string { return x.owner }

// SetOwner sets the assistant owner used to scope mention matching.
func (x *Index) SetOwner(owner string) { x.owner = owner }

// AddTask indexes one open task and its repository exclusions.
func (x *Index) AddTask(t todobook.Todo, repos []repository.TaskRepository, excluded map[string]bool) {
	x.tasks[t.ID] = t
	waitRef, waitAt := todobook.InboxForwardWait(t)
	var reviewLinks []string
	if t.Supervision != nil {
		for _, r := range t.Supervision.Reviews {
			reviewLinks = append(reviewLinks, r.Link)
		}
	}
	x.index.Add(NewForwardTask(t.ID).
		WithDelivery(t.PRURL, t.PRs).
		WithInboxItem(t.InboxItem).
		WithReviewLinks(reviewLinks).
		WithWait(waitRef, waitAt), repos, excluded)
}

// AddChatWriter records a user chat that an active task agent spoke in.
func (x *Index) AddChatWriter(machineID, sessionID, feed string, at time.Time) {
	tasksByAgent := map[todobook.SessionRef][]string{}
	for id, t := range x.tasks {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := todobook.SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				tasksByAgent[ref] = append(tasksByAgent[ref], id)
			}
		}
	}
	ref := todobook.SessionRef{MachineID: machineID, SessionID: sessionID}
	for _, id := range tasksByAgent[ref] {
		t := x.tasks[id]
		if t.Thread != nil && t.Thread.ChatID == feed {
			continue
		}
		x.index.AddChatWriter(feed, id, at)
	}
}

func (x *Index) waitSince(id string) time.Time {
	_, at := todobook.InboxForwardWait(x.tasks[id])
	return at
}

// Candidate is one task match with the peers that shared the item's references.
type Candidate struct {
	todo         todobook.Todo
	peers        []string
	canonicalURL string
	matchKind    string
	wait         bool
}

func (c Candidate) Todo() todobook.Todo  { return c.todo }
func (c Candidate) Peers() []string      { return c.peers }
func (c Candidate) CanonicalURL() string { return c.canonicalURL }
func (c Candidate) MatchKind() string    { return c.matchKind }
func (c Candidate) Wait() bool           { return c.wait }

// Candidates returns the current, delivered matches for an item subject.
func (x *Index) Candidates(it Subject) []Candidate {
	recipients := x.index.Recipients(it, x.waitSince)
	var ids []string
	for _, fm := range recipients {
		ids = append(ids, fm.TaskID())
	}
	var out []Candidate
	for _, fm := range recipients {
		t, ok := x.tasks[fm.TaskID()]
		if !ok || fm.Delivered(it) {
			continue
		}
		out = append(out, Candidate{
			todo: t, peers: ids, canonicalURL: fm.CanonicalURL(),
			matchKind: fm.Kind(), wait: fm.Wait(),
		})
	}
	return out
}
