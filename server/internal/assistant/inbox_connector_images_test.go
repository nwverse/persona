package assistant

import (
	"github.com/nwverse/persona/server/internal/connectorwire"
	"testing"
	"time"
)

func TestConnectorSameMoveGainsPreviewImageWithoutRecount(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	h.inbox.mu.Lock()
	defer h.inbox.mu.Unlock()
	move := thing("image", now)
	h.inbox.applyConnector("example", "Example", []connectorwire.InboxThing{move}, now)
	item := openItems(h)[0]
	count := item.Count
	move.PreviewMedia = []connectorwire.ThreadMedia{{Kind: "image", Ref: "om_example/img_example"}}
	changed := h.inbox.applyConnector("example", "Example", []connectorwire.InboxThing{move}, now)
	if len(changed) != 1 || len(item.Connector.PreviewMedia) != 1 || item.Count != count {
		t.Fatalf("changed=%d item=%+v", len(changed), item)
	}
	if changed = h.inbox.applyConnector("example", "Example", []connectorwire.InboxThing{move}, now); len(changed) != 0 {
		t.Fatal("same media changed again")
	}
}
