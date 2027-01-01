package serve

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The inbox.collect payload the extension serializes must decode into the host connector wire type with the
// same JSON keys: the hub reads thread_state and the external_object tag from connectorwire.InboxThing (#52205).
func TestCollectResultJSONMapsThreadStateAndExternalObject(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			th := connector.InboxThing{
				Thread:      "example-org/example-repo#12",
				Kind:        "review_requested",
				URL:         "https://github.com/example-org/example-repo/pull/12",
				ThreadState: state,
				Tags: []connector.Tag{
					{Key: connector.TagRepo, Value: "example-org/example-repo", Name: "example-org/example-repo"},
					{Key: connector.TagExternalObject, Value: "https://github.com/example-org/example-repo/pull/12"},
				},
			}
			raw, err := json.Marshal(CollectResult{Things: []connector.InboxThing{th}})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"thread_state":"`+state+`"`) {
				t.Fatalf("raw JSON misses thread_state=%q: %s", state, raw)
			}
			var decoded wire.ConnectorCollectResult
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("hub wire type cannot decode the collect result: %v\n%s", err, raw)
			}
			if len(decoded.Things) != 1 || decoded.Things[0].ThreadState != state {
				t.Fatalf("thread_state did not map: %+v", decoded.Things)
			}
			var externalObject string
			for _, tag := range decoded.Things[0].Tags {
				if tag.Key == "external_object" {
					externalObject = tag.Value
				}
			}
			if externalObject != "https://github.com/example-org/example-repo/pull/12" {
				t.Fatalf("external_object tag did not map: %+v", decoded.Things[0].Tags)
			}
		})
	}

	// An unset state stays omitted (omitempty) and decodes to the empty value, as before the field existed.
	raw, err := json.Marshal(CollectResult{Things: []connector.InboxThing{{Thread: "x", Kind: "ci_failed"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "thread_state") {
		t.Fatalf("empty thread_state must be omitted: %s", raw)
	}
	var decoded wire.ConnectorCollectResult
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Things[0].ThreadState != "" {
		t.Fatalf("unexpected thread state: %+v", decoded.Things[0])
	}
}
