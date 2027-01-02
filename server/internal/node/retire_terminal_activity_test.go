package node

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestAutomaticTerminalClosePreservesOrcaSetting(t *testing.T) {
	n, f, _ := orcaSession(t)
	out, err := request(t, n, nodeproto.StopIfIdle, map[string]any{
		"session_id": sidA, "retire": true, "stop_cause": "task_completed", "close_terminal": true,
	})
	if err != nil || out["closed"] != true || len(f.Trace("terminal.close")) != 1 {
		t.Fatalf("Orca close-on-end changed to a stop-only fallback: %v, %v, %v", out, err, f.Trace())
	}
}

func TestAutomaticTerminalCloseRechecksInputBeforeClosing(t *testing.T) {
	for _, change := range []string{"idle", "input", "cancelled"} {
		t.Run(change, func(t *testing.T) {
			n, f, _ := closeAfterExitFixture(t)
			f.reset()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var once sync.Once
			var input chan error
			inspected := make(chan struct{})
			f.after(func(c herdrCall) {
				if c.Method != "pane.process_info" {
					return
				}
				once.Do(func() {
					switch change {
					case "input":
						input = make(chan error, 1)
						go func() {
							unlock, err := n.execution().InputTurn(ctx, sidA, &n.sessionLaunch, n.books().Switches())
							if err == nil {
								unlock()
							}
							input <- err
						}()
						waitFor(t, "input queued during terminal inspection", func() bool {
							return !n.execution().Input().Idle(sidA, 0)
						})
					case "cancelled":
						cancel()
					}
					close(inspected)
				})
			})
			out, err := n.handle(ctx, nodeproto.StopIfIdle, json.RawMessage(`{"session_id":"`+sidA+`","retire":true,"stop_cause":"task_completed","close_terminal":true}`))
			select {
			case <-inspected:
			case <-time.After(5 * time.Second):
				t.Fatal("cleanup did not reach terminal inspection")
			}
			if input != nil {
				select {
				case inputErr := <-input:
					if inputErr != nil {
						t.Fatal(inputErr)
					}
				case <-ctx.Done():
					t.Fatal("queued input did not get its turn")
				}
			}
			if change == "idle" {
				b, _ := json.Marshal(out)
				var result struct {
					Closed bool `json:"closed"`
				}
				_ = json.Unmarshal(b, &result)
				if err != nil || !result.Closed || len(f.trace("pane.close")) != 1 {
					t.Fatalf("idle marked terminal was not closed: %v, %v", out, err)
				}
			} else {
				if err == nil {
					t.Fatal("terminal cleanup ignored activity at its irreversible boundary")
				}
				if change == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled cleanup: %v", err)
				}
				closesNothing(t, f)
			}
			if keys := f.trace("pane.send_keys"); len(keys) != 0 {
				t.Fatalf("an already exited Agent was interrupted: %v", keys)
			}
		})
	}
}
