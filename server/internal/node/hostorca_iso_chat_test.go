//go:build orcaiso && (!node_shard || node_host)

package node

// An Orca chat's waiting messages (#41192) in an isolated Orca runtime (hostorca_iso_test.go), through the node's own
// Orca bridge, with a stand-in for the chat's agent (orcaisotest.ChatAgent): no model, no account, no network.
//
//	PERSONA_ORCA_ISO_SERVER=<Orca server install> go test -tags orcaiso -run OrcaIsolatedChatQueue ./internal/node/ -v

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// isoPicture is a PNG of one pixel.
const isoPicture = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// Messages sent while the agent works wait and are listed; one is taken back with its picture and two change places; the
// next goes to the agent now, as does one sent for the running turn: into the turn where the agent takes one there, after
// a stop where it does not. What waits goes in at the end of a turn, and after a stop once something else does. Each
// message reaches the agent once, and the chat shows it once.
func TestOrcaIsolatedChatQueue(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		steers      bool
	}{{"into the running turn", "omp", true}, {"after stopping it", "grok", false}} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "3f0c9a52-1d7e-4b86-a0c4-5e2d8b7f6a19"
			o := orcaisotest.Start(t)
			agent := o.ChatAgent(t, tc.agent, tc.steers)
			if err := o.Client.CreateChat(isoCtx(t), "persona-"+id, "", "id:"+o.Space, tc.agent, "one", nil, nil); err != nil {
				t.Fatal(err)
			}
			n, _ := orcaBridgeNodeAt(t, o.Client)
			row := func(status string, waits ...string) {
				t.Helper()
				var s proto.Session
				defer func() {
					if t.Failed() {
						t.Logf("the row: %s, waiting %q", s.Status, s.Queued)
					}
				}()
				waitWithin(t, 20*time.Second, status+" with "+strings.Join(waits, ", ")+" waiting", func() bool {
					freshOffline()
					s = listed(t, n)[id]
					return s.Status == status && slices.Equal(s.Queued, waits)
				})
			}
			got := func(want ...string) {
				t.Helper()
				defer func() {
					if t.Failed() {
						t.Logf("the agent got %q", agent.Got())
					}
				}()
				waitWithin(t, 20*time.Second, "the agent to get "+strings.Join(want, ", "), func() bool { return len(agent.Got()) >= len(want) })
				if all := agent.Got(); !slices.Equal(all, want) {
					t.Fatalf("the agent got %q, want %q", all, want)
				}
			}
			call := func(method string, params map[string]any, want string) {
				t.Helper()
				params["session_id"] = id
				if out, err := nodeCall(t, n, method, params); err != nil || string(out) != want {
					t.Fatalf("%s %v answers %s, %v, want %s", method, params, out, err, want)
				}
			}
			send := func(text string, more map[string]any, want string) {
				t.Helper()
				params := map[string]any{"text": text, "client_msg_id": "m-" + text}
				for k, v := range more {
					params[k] = v
				}
				call("session.send", params, want)
			}
			picture := map[string]any{"images": []proto.Image{{Mime: "image/png", Data: isoPicture}}}
			if raw, err := base64.StdEncoding.DecodeString(isoPicture); err != nil || len(raw) == 0 {
				t.Fatal(err)
			}

			got("one")
			row(proto.StatusWorking)
			send("two", picture, `{"ok":true,"queued":true}`)
			send("two", picture, `{"ok":true}`) // again, as after a lost answer: the node knows it
			send("three", picture, `{"ok":true,"queued":true}`)
			w := orcart.Write{SessionID: "persona-" + id, OperationID: orcart.OperationID(time.Now(), "four")}
			for range 2 { // one the bridge did not send; Orca too keeps one message of an operation sent again
				if queued, err := o.Client.SendChat(isoCtx(t), w, "four", nil, false); err != nil || !queued {
					t.Fatalf("a message behind the turn: queued %v, %v", queued, err)
				}
			}
			row(proto.StatusWorking, "two", "three", "four")
			call("session.queue.edit", map[string]any{"keep": []int{2, 1}},
				`{"queue":["two","three","four"],"images":[[{"mime":"image/png","data":"`+isoPicture+`"}],[{"mime":"image/png","data":"`+isoPicture+`"}],null]}`)
			row(proto.StatusWorking, "four", "three")
			call("session.queue.send_now", map[string]any{}, `{"sent":true}`)
			got("one", "four")
			row(proto.StatusWorking, "three")
			send("five", map[string]any{"steer": true}, `{"ok":true}`)
			got("one", "four", "five")
			row(proto.StatusWorking, "three")
			agent.End(t)
			got("one", "four", "five", "three <image>")
			row(proto.StatusWorking)

			send("six", nil, `{"ok":true,"queued":true}`)
			send("seven", nil, `{"ok":true,"queued":true}`)
			row(proto.StatusWorking, "six", "seven")
			call("session.interrupt", map[string]any{}, `{"ok":true,"state":"cancelling"}`)
			row(proto.StatusDone, "six", "seven") // Orca holds them until something goes in
			call("session.queue.send_now", map[string]any{}, `{"sent":true}`)
			got("one", "four", "five", "three <image>", "six")
			row(proto.StatusWorking, "seven")
			agent.End(t)
			got("one", "four", "five", "three <image>", "six", "seven")
			agent.End(t)
			row(proto.StatusDone)

			raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": id, "limit": 200})
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if err != nil || json.Unmarshal(raw, &page) != nil {
				t.Fatalf("%s, %v", raw, err)
			}
			var shown []string
			for _, item := range page.Items {
				if item.Role == "user" && item.Text != "" {
					shown = append(shown, item.Text)
				}
			}
			if want := []string{"one", "four", "five", "three", "six", "seven"}; !slices.Equal(shown, want) {
				t.Fatalf("the chat shows %q, want %q", shown, want)
			}
		})
	}
}
