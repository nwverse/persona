//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Trying triage on a dry run's items (#5278): each is asked about as the Inbox would be handed it, under its rules
// and its kind's words, at most three; nothing becomes an item or is written.
func TestInboxTriagePreviewKeepsNothing(t *testing.T) {
	h := newInboxHub(t)
	model, client := newTriageModel(t, "ok", `{"tier":"noise","summary":"A newsletter","reason":"bulk"}`)
	h.in.setModel(client)
	thing := func(title string) connector.InboxThing {
		return connector.InboxThing{Thread: "sub:x:" + title, Kind: "sub_notice", Title: title, Context: title + "\nnews@example.com · 11-12 09:00",
			At: time.Now(), Last: title, Rules: "Newsletters are noise"}
	}
	v := h.Service.inbox.triage.Preview(context.Background(), assistantwire.InboxTriagePreview{Name: "News",
		Kinds:  map[string]string{"sub_notice": "A notice from the News subscription"},
		Things: []connector.InboxThing{thing("one"), thing("two"), thing("three"), thing("four")}})
	if len(v) != 3 || v[0].Tier != "noise" || v[0].Summary != "A newsletter" || v[2].Reason != "bulk" {
		t.Fatalf("verdicts: %+v", v)
	}
	calls := model.asked()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	for _, c := range calls {
		if !strings.Contains(c.System, "Newsletters are noise") || !strings.Contains(c.User, "A notice from the News subscription") {
			t.Errorf("asked without its rules or its kind's words: %+v", c)
		}
	}
	h.Service.inbox.Hold()
	n := len(h.Service.inbox.look().Items())
	h.Service.inbox.Release()
	h.st.imu.Lock()
	stored := len(h.st.rows)
	h.st.imu.Unlock()
	if n != 0 || stored != 0 {
		t.Errorf("a preview left %d items, %d stored", n, stored)
	}
	model.mode.Store("quota")
	if v := h.Service.inbox.triage.Preview(context.Background(), assistantwire.InboxTriagePreview{Things: []connector.InboxThing{thing("x")}}); len(v) != 1 ||
		v[0].Tier != "" || v[0].State != assist.Paused || v[0].Why == "" {
		t.Errorf("a model out of quota says why: %+v", v)
	}
}
