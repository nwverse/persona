package imessagetest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

func TestReaderRevocationDiscardsInFlightContent(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%t", resume), func(t *testing.T) {
			var handed atomic.Bool
			handed.Store(true)
			var c *Remote
			c = newRemoteWithGate(t, "mac", "Mac", func(_ context.Context, method string, params, out any) error {
				if method == imessagewire.MethodList {
					return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok"}]}`), out)
				}
				if params.(map[string]any)["keep"] != KeepContacts {
					t.Fatalf("unscoped request: %v", params)
				}
				handed.Store(false)
				if resume {
					handed.Store(true)
				}
				if method == imessagewire.MethodChanges {
					return json.Unmarshal([]byte(`{"next":"42","more":true,"batches":[{"chat":{"id":"imessage-0123456789ab"}}]}`), out)
				}
				return json.Unmarshal([]byte(olderPage), out)
			}, &handed)
			_ = c.checkSync(t)

			// When the host gate flips off before the next call, archive.changes refuses without advancing.
			handed.Store(false)
			batches, next, more, err := c.Changes(t.Context(), "17", 0)
			if len(batches) != 0 || more || err == nil {
				t.Errorf("retired archive page: %+v %q %t %v", batches, next, more, err)
			}
			query := connectorwire.CatalogQuery{Source: ID, Tool: "read", Args: json.RawMessage(`{"chat":"imessage-0123456789ab"}`)}
			if answer, err := c.CatalogCall(t.Context(), query); answer != "" || err == nil {
				t.Errorf("retired subscription returned history: %s %v", answer, err)
			}
		})
	}
}

func TestReaderRejectsBrokenCheckpoint(t *testing.T) {
	for _, response := range []string{`{}`, `{"next":"bad"}`, `{"next":"16"}`, `{"next":"17","more":true}`} {
		remote, _ := personaRemote(t, map[string]string{imessagewire.MethodChanges: response})
		batches, next, more, err := remote.Changes(t.Context(), "17", 0)
		if err == nil || len(batches) != 0 || more {
			t.Errorf("accepted %s: batches=%v next=%q more=%t err=%v", response, batches, next, more, err)
		}
	}
}

func TestReaderAllowsFinalPageRedelivery(t *testing.T) {
	remote, _ := personaRemote(t, map[string]string{imessagewire.MethodChanges: `{"next":"17","batches":[{"chat":{"id":"imessage-0123456789ab"},"messages":[{"id":"17"}]}]}`})
	batches, next, more, err := remote.Changes(t.Context(), "17", 0)
	if err != nil || len(batches) != 1 || next != "17" || more {
		t.Fatalf("could not settle an already committed page: %+v %q %t %v", batches, next, more, err)
	}
}
