package deltatest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/inboxdelta"
)

// Compare checks the cursor-aware response against the original two-stage
// pipeline, which stamped a decoded copy of the finished, localized merge.
func Compare(t *testing.T, raw []byte, merge func(ids []string, bodies [][]byte) (actual, unstamped []byte)) {
	t.Helper()
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '{' || !json.Valid(raw) {
		return
	}
	// Keep the caller's form cache across a full read, a delta, a second
	// manager forcing decoded fallback and a fresh full read.
	for _, mode := range []string{"full", "delta", "decoded", "warm"} {
		delta := mode == "delta" || mode == "decoded"
		prefix := `{"cursor":"a","removed":[{"id":"gone","manager":"old"}],`
		if delta {
			prefix += `"delta":true,`
		}
		body := append([]byte(prefix), raw[1:]...)
		var head assistantwire.InboxSinceHead
		if json.Unmarshal(body, &head) != nil || head.Cursor == "" || head.Delta != delta || head.Partial {
			continue
		}
		ids, bodies := []string{"m<&>"}, [][]byte{body}
		heads := []assistantwire.InboxSinceHead{head}
		if delta {
			ids = append(ids, "second")
			secondBody := `{"cursor":"b","delta":true,"items":[{"id":"b","title":"<b>"}],"removed":[{"id":"gone"}]}`
			if mode == "decoded" {
				secondBody = `{"\u0061s_of":"t",` + secondBody[1:]
			}
			bodies = append(bodies, []byte(secondBody))
			var second assistantwire.InboxSinceHead
			if err := json.Unmarshal(bodies[1], &second); err != nil {
				t.Fatal(err)
			}
			heads = append(heads, second)
		}
		got, merged := merge(ids, bodies)
		var top map[string]json.RawMessage
		if err := json.Unmarshal(merged, &top); err != nil {
			t.Fatal(err)
		}
		inboxdelta.Stamp(top, ids, heads, false, delta)
		want, err := json.Marshal(top)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, append(want, '\n')) {
			t.Fatalf("%s: got %.500s, want %.500s", mode, got, want)
		}
	}
}

// InboxBody is an inbox answer of n items made from the mock hub's (scripts/mock/inbox_events.json, their Chinese
// chain text kept), encoded as the manager encodes it (apierr.WriteJSON: HTML escaped).
func InboxBody(tb testing.TB, root string, n int) []byte {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "scripts", "mock", "inbox_events.json"))
	if err != nil {
		tb.Fatal(err)
	}
	var fixture struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Items) == 0 {
		tb.Fatalf("inbox_events.json: %v", err)
	}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	items := make([]map[string]any, n)
	for i := range items {
		dec := json.NewDecoder(bytes.NewReader(fixture.Items[i%len(fixture.Items)]))
		dec.UseNumber()
		if err := dec.Decode(&items[i]); err != nil {
			tb.Fatal(err)
		}
		items[i]["id"] = fmt.Sprintf("%s:seed%05d", items[i]["source"], i)
		items[i]["updated_at"] = at.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339Nano)
	}
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(map[string]any{"as_of": at.Format(time.RFC3339Nano), "items": items,
		"triage": map[string]any{"waiting": 3, "reason": "", "sources": []any{}}})
	return b.Bytes()
}
