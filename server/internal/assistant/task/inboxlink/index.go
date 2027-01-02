package inboxlink

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// Index is the forward index matched against the open tasks it was built from.
type Index struct {
	index   *ForwardIndex
	tasks   map[string]todobook.Todo
	byAgent map[todobook.SessionRef][]string // the tasks of each active Agent
}

// NewIndex creates an empty forward index.
func NewIndex() *Index {
	return &Index{index: NewForwardIndex(), tasks: map[string]todobook.Todo{}, byAgent: map[todobook.SessionRef][]string{}}
}

// AddTask indexes one open task and its repository exclusions.
func (x *Index) AddTask(t todobook.Todo, repos []repository.TaskRepository, excluded map[string]bool) {
	x.tasks[t.ID] = t
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			ref := todobook.SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
			x.byAgent[ref] = append(x.byAgent[ref], t.ID)
		}
	}
	waitRef, waitAt := todobook.InboxForwardWait(t)
	var reviewLinks []string
	if t.Supervision != nil { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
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

// HasAgent reports whether ref is an active Agent of an indexed task.
func (x *Index) HasAgent(ref todobook.SessionRef) bool { return len(x.byAgent[ref]) > 0 }

// AddChatWriter records a user chat that the active task Agent ref spoke in. Add the tasks first.
func (x *Index) AddChatWriter(ref todobook.SessionRef, feed string, at time.Time) {
	for _, id := range x.byAgent[ref] {
		t := x.tasks[id]
		if t.Thread != nil && t.Thread.ChatID == feed {
			continue // the verified topic follow-up owns messages in this bound chat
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

// WithoutPeers is the candidate for a verification or retry, which cannot introduce another destination.
func (c Candidate) WithoutPeers() Candidate { c.peers = nil; return c }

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
