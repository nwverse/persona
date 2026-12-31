package hubconn

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
)

func rapidRecentChatsPage(id string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"chats": []map[string]any{{
			"id": id, "name": "Chat " + id, "last": time.Now().UTC().Format(time.RFC3339), "unread": 0,
		}},
	})
	return raw
}

func rapidListStatusPage(state string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"connectors": []map[string]any{{"id": imessagewire.ID, "status": state}},
	})
	return raw
}

func rapidNoopChanged(string) {}

// TestCheckRapidFenceAppliesNewestCall exhausts the old/new outcome matrix while the newest call count is
// generated, and asserts the monotonic sequence fence keeps the newer status.
func TestCheckRapidFenceAppliesNewestCall(t *testing.T) {
	var cov struct {
		oldOK, oldError, oldCanceled, newOK, newError, newestRuns int
	}
	rapid.Check(t, func(rt *rapid.T) {
		newestRuns := rapid.IntRange(1, 3).Draw(rt, "newest-runs")
		for oldOutcome := 0; oldOutcome < 3; oldOutcome++ {
			for newOutcome := 0; newOutcome < 2; newOutcome++ {
				entered := make(chan struct{})
				release := make(chan struct{})
				var calls atomic.Int32
				var unexpected atomic.Int32
				c := New(Config{
					Machine: "mac-1",
					Name:    func() string { return "Mac" },
					Nodes: func(ctx context.Context, _, method string, _ any, out any) error {
						if method != imessagewire.MethodList {
							unexpected.Add(1)
							return nil
						}
						if calls.Add(1) == 1 {
							close(entered)
							select {
							case <-release:
							case <-ctx.Done():
								return ctx.Err()
							}
							switch oldOutcome {
							case 0:
								return json.Unmarshal(rapidListStatusPage("ok"), out)
							case 1:
								return ErrOffline
							default:
								return context.Canceled
							}
						}
						if newOutcome == 0 {
							return json.Unmarshal(rapidListStatusPage("ok"), out)
						}
						return ErrOffline
					},
				})

				var wg sync.WaitGroup
				wg.Add(1)
				go func() { defer wg.Done(); c.Check(context.Background()) }()
				<-entered
				for i := 0; i < newestRuns; i++ {
					c.Check(context.Background())
				}
				close(release)
				wg.Wait()

				if unexpected.Load() != 0 {
					rt.Fatalf("unexpected method calls: %d", unexpected.Load())
				}
				st := c.Status(context.Background())
				if newOutcome == 0 {
					if st.State != StateOK {
						rt.Fatalf("old=%d new=%d: newer ok lost, status=%+v", oldOutcome, newOutcome, st)
					}
					cov.newOK++
				} else {
					if st.State != StateError || !strings.Contains(st.Error, "不在线") {
						rt.Fatalf("old=%d new=%d: newer offline lost, status=%+v", oldOutcome, newOutcome, st)
					}
					cov.newError++
				}
				switch oldOutcome {
				case 0:
					cov.oldOK++
				case 1:
					cov.oldError++
				default:
					cov.oldCanceled++
				}
				cov.newestRuns += newestRuns
			}
		}
	})

	if cov.oldOK < 10 || cov.oldError < 10 || cov.oldCanceled < 10 || cov.newOK < 10 || cov.newError < 10 {
		t.Fatalf("anti-vacuity fence coverage: %+v", cov)
	}
	if cov.newestRuns == 0 {
		t.Fatal("anti-vacuity: newest-runs generator never drew")
	}
}

// TestLookRapidFenceKeepsNewestPage blocks the oldest look and runs generated newer looks, asserting the older
// page (success, error or cancellation) cannot replace the newer inbox snapshot.
func TestLookRapidFenceKeepsNewestPage(t *testing.T) {
	var cov struct {
		oldChats, oldError, oldCanceled, newestRuns int
	}
	rapid.Check(t, func(rt *rapid.T) {
		newestRuns := rapid.IntRange(1, 3).Draw(rt, "newest-runs")
		for oldOutcome := 0; oldOutcome < 3; oldOutcome++ {
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			c := New(Config{
				Machine: "mac-1",
				Name:    func() string { return "Mac" },
				Nodes: func(ctx context.Context, _, method string, _ any, out any) error {
					if method != imessagewire.MethodChats {
						return nil
					}
					if calls.Add(1) == 1 {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
						switch oldOutcome {
						case 0:
							return json.Unmarshal(rapidRecentChatsPage("imessage-old"), out)
						case 1:
							return ErrOffline
						default:
							return context.Canceled
						}
					}
					return json.Unmarshal(rapidRecentChatsPage("imessage-new"), out)
				},
			})

			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); c.look(context.Background(), rapidNoopChanged) }()
			<-entered
			for i := 0; i < newestRuns; i++ {
				c.look(context.Background(), rapidNoopChanged)
			}
			close(release)
			wg.Wait()

			things := c.Collect(context.Background())
			if things == nil || len(things) != 1 || things[0].Thread != "imessage-new" {
				rt.Fatalf("old=%d newestRuns=%d: inbox=%+v", oldOutcome, newestRuns, things)
			}
			switch oldOutcome {
			case 0:
				cov.oldChats++
			case 1:
				cov.oldError++
			default:
				cov.oldCanceled++
			}
			cov.newestRuns += newestRuns
		}
	})

	if cov.oldChats < 10 || cov.oldError < 10 || cov.oldCanceled < 10 {
		t.Fatalf("anti-vacuity look fence coverage: %+v", cov)
	}
}

// TestRevocationRapidGenerationCAS runs revoke/resume interleavings around in-flight reads and asserts a stale
// generation can never populate inbox memory after sharing was revoked, while a fresh read after resume can.
func TestRevocationRapidGenerationCAS(t *testing.T) {
	var cov struct {
		revokeResume, stayRevoked, multiToggle, canceled, freshPopulated int
	}
	rapid.Check(t, func(rt *rapid.T) {
		for scenario := 0; scenario < 4; scenario++ {
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			c := New(Config{
				Machine: "mac-1",
				Name:    func() string { return "Mac" },
				Nodes: func(ctx context.Context, _, method string, _ any, out any) error {
					if method != imessagewire.MethodChats {
						return nil
					}
					if calls.Add(1) == 1 {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
						switch scenario {
						case 0, 2:
							return ErrNotHanded
						case 1:
							return json.Unmarshal(rapidRecentChatsPage("imessage-stale"), out)
						default:
							return ctx.Err()
						}
					}
					return json.Unmarshal(rapidRecentChatsPage("imessage-fresh"), out)
				},
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); c.look(ctx, rapidNoopChanged) }()
			<-entered

			switch scenario {
			case 0:
				c.setHandedOff()
				cov.revokeResume++
			case 1:
				c.setHandedOff()
				cov.stayRevoked++
			case 2:
				c.setHandedOff()
				c.setHandedOff()
				cov.multiToggle++
			default:
				cancel()
				cov.canceled++
			}

			close(release)
			wg.Wait()

			things := c.Collect(context.Background())
			if things == nil || len(things) != 0 {
				rt.Fatalf("scenario=%d: stale inbox=%+v", scenario, things)
			}

			c.look(context.Background(), rapidNoopChanged)
			things = c.Collect(context.Background())
			if len(things) != 1 || things[0].Thread != "imessage-fresh" {
				rt.Fatalf("scenario=%d: fresh read did not populate: %+v", scenario, things)
			}
			cov.freshPopulated++
		}
	})

	if cov.revokeResume < 10 || cov.stayRevoked < 10 || cov.multiToggle < 10 ||
		cov.canceled < 10 || cov.freshPopulated < 10 {
		t.Fatalf("anti-vacuity revocation coverage: %+v", cov)
	}
}
