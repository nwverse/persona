package source

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/connector"
)

// A connector's parent is kept unless the user set one; it replaces one continues set; a bad one is ignored.
func TestInboxParentOffers(t *testing.T) {
	b := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	book := ledgertest.Look(b)
	book.Hold()
	defer book.Release()
	for _, id := range []string{"a", "b"} {
		book.Items()[id] = &record.InboxItem{ID: id, Source: "mail", Kind: record.KindMail, Title: id, UpdatedAt: time.Now()}
	}
	it := book.Items()["b"]
	b.OfferParent(it, &record.InboxParent{Kind: ledger.ParentInbox, ID: "a", By: ledger.ParentByContinues})
	b.OfferParent(it, Parent(connector.InboxThing{Parent: &connector.ThingParent{Kind: "todo", ID: "t1"}}))
	if *it.Parent != (record.InboxParent{Kind: record.ParentTodo, ID: "t1", By: ledger.ParentByConnector}) {
		t.Fatalf("connector's did not replace continues: %+v", it.Parent)
	}
	b.OfferParent(it, Parent(connector.InboxThing{Parent: &connector.ThingParent{Kind: "agent", ID: "gateway:agent/key"}}))
	if *it.Parent != (record.InboxParent{Kind: ledger.ParentAgent, ID: "gateway:agent/key", By: ledger.ParentByConnector}) {
		t.Fatalf("connector's personal Agent was not kept: %+v", it.Parent)
	}
	b.OfferParent(it, &record.InboxParent{Kind: ledger.ParentInbox, ID: "a", By: ledger.ParentByContinues})
	if it.Parent.By != ledger.ParentByConnector {
		t.Fatalf("continues replaced the connector's: %+v", it.Parent)
	}
	it.Parent = &record.InboxParent{Kind: ledger.ParentSession, ID: "m/s", By: ledger.ParentByUser}
	b.OfferParent(it, Parent(connector.InboxThing{Parent: &connector.ThingParent{Kind: "todo", ID: "t2"}}))
	if it.Parent.By != ledger.ParentByUser {
		t.Fatalf("the user's was replaced: %+v", it.Parent)
	}
	if p := Parent(connector.InboxThing{Parent: &connector.ThingParent{Kind: "chat", ID: "x"}}); p != nil {
		t.Fatalf("bad kind kept: %+v", p)
	}
	book.Items()["a"].Parent = &record.InboxParent{Kind: ledger.ParentInbox, ID: "b", By: ledger.ParentByUser}
	c := book.Items()["a"]
	c.Parent = nil
	book.Items()["b"].Parent = &record.InboxParent{Kind: ledger.ParentInbox, ID: "a", By: ledger.ParentByContinues}
	b.OfferParent(c, &record.InboxParent{Kind: ledger.ParentInbox, ID: "b", By: ledger.ParentByConnector})
	if c.Parent != nil {
		t.Fatalf("a cycle was offered and kept: %+v", c.Parent)
	}
}
