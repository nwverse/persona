package organize

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An item's parent (#2128, docs/assistant/inbox.md "Relationships: parents and children"): what the item grew out of, so a thing that started in a chat, became
// a todo and went to a few agents reads as one line. The parent is another item, a todo, an Agent session or a personal
// Agent session; it comes from the event it continues, from its connector (InboxThing.Parent) or from the user. Persona
// only keeps it, lists it and links to it: nothing guesses one, and todos keep no tree of their own
// (docs/assistant/todos.md "Design trade-offs").

// SetParent is the user's PUT on an item's parent: p, or nil to take it off.
func (s *Organizer) SetParent(ctx context.Context, id string, p *record.InboxParent) (record.InboxItem, int, error) {
	it, code, err := s.book.SetParent(ctx, id, p)
	if errors.Is(err, ledger.ErrNotPersisted) {
		return record.InboxItem{}, http.StatusInternalServerError, ledger.ErrNotPersisted
	}
	return it, code, err
}

// tree is a node's line: its ancestors (nearest first; the last may be a todo's or a session's reference with no
// item) and the items right under it, oldest first.
type tree struct {
	Node      record.InboxParent `json:"node"`
	Item      *record.InboxItem  `json:"item,omitempty"` // the node itself when it is an item
	Ancestors []treeUp           `json:"ancestors"`
	Children  []record.InboxItem `json:"children"`
}

// treeUp is one ancestor: an item (Item set) or the todo / session / personal Agent / gone item a chain ends on
// (Item nil).
type treeUp struct {
	record.InboxParent
	Item *record.InboxItem `json:"item,omitempty"`
}

func (s *Organizer) inboxTree(kind, id string) (tree, error) {
	t, err := s.book.Tree(kind, id)
	if err != nil {
		return tree{}, err
	}
	out := tree{Node: record.InboxParent(t.Node()), Ancestors: []treeUp{}, Children: []record.InboxItem{}}
	if t.Item() != nil {
		c := *t.Item()
		out.Item = &c
	}
	for _, up := range t.Ancestors() {
		u := treeUp{InboxParent: record.InboxParent(up.Parent())}
		if up.Item() != nil {
			c := *up.Item()
			u.Item = &c
		}
		out.Ancestors = append(out.Ancestors, u)
	}
	out.Children = append(out.Children, t.Children()...)
	return out, nil
}

func (s *Organizer) registerParents(handle func(string, http.HandlerFunc)) {
	// PUT {kind, id} sets the item's parent; null or {} takes it off. (No DELETE: it would clash with
	// DELETE /api/v1/inbox/mutes/{id}.)
	handle("PUT /api/v1/inbox/{id}/parent", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeSetInboxParent(s.gate, w, r,
			func(p *record.InboxParent) (string, string) { return p.Kind, p.ID },
			s.host.AllowParent, s.SetParent)
	})
	handle("GET /api/v1/inbox/tree/{kind}/{id...}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxTree(s.gate, w, r, s.inboxTree,
			func(t tree, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (tree, bool) {
				unshown := false
				if t.Node.Kind == record.ParentTodo {
					unshown = s.host.HiddenParent(r.Context(), t.Node.ID)
				}
				// Filter under the ledger's lock; the tree contains only snapshots.
				ups := make([]ledger.TreeUp, 0, len(t.Ancestors))
				for _, up := range t.Ancestors {
					ups = append(ups, ledger.NewTreeUp(up.InboxParent, up.Item))
				}
				ok, children, ancestors := s.book.FilterTree(t.Item, t.Children, ups, visCfg, allowed)
				t.Children = children
				t.Ancestors = make([]treeUp, 0, len(ancestors))
				for _, up := range ancestors {
					u := treeUp{InboxParent: record.InboxParent(up.Parent())}
					if up.Item() != nil {
						c := *up.Item()
						u.Item = &c
					}
					t.Ancestors = append(t.Ancestors, u)
				}
				if unshown {
					t.Children = []record.InboxItem{}
				}
				return t, ok
			},
			func(w http.ResponseWriter, r *http.Request, t tree) bool {
				var others []*record.InboxItem
				if t.Item != nil {
					others = append(others, t.Item)
				}
				for _, a := range t.Ancestors {
					if a.Item != nil {
						others = append(others, a.Item)
					}
				}
				return s.projectItems(w, r, t.Children, others...)
			},
			func(err error) bool { return errors.Is(err, ledger.ErrNoItem) })
	})
}
