package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexcache"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"pgregory.net/rapid"
)

func TestQueueInputRequiresReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		queued         bool
	}{
		{"accepted", `{"result":{"queuedSubmission":{"id":"submission"}}}`, true},
		{"missing ID", `{"result":{"queuedSubmission":{}}}`, false},
		{"refused", `{"error":{"code":-1,"message":"refused"}}`, false},
		{"disconnected", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var conn *CodexConn
			conn = NewCodexWire(nil, func(frame []byte) error {
				if tc.response == "" {
					return context.Canceled
				}
				var req, reply agentexec.CodexMessage
				if json.Unmarshal(frame, &req) != nil || req.Method != "thread/queue/add" || json.Unmarshal([]byte(tc.response), &reply) != nil {
					t.Fatal("invalid request or reply")
				}
				reply.ID = req.ID
				conn.Receive(reply)
				return nil
			}, nil)
			ctx, receipt := sessionexec.WithQueueReceipt(t.Context())
			err := conn.queueInput(ctx, "thread", "client", nil)
			if (err == nil) != tc.queued || receipt.Queued() != tc.queued || receipt.Durable() {
				t.Fatalf("queued=%v durable=%v err=%v", receipt.Queued(), receipt.Durable(), err)
			}
		})
	}
}

func TestQueueRenewalChecksConnection(t *testing.T) {
	for _, event := range []string{"lost", "renamed", "exited", "expired", "handed over"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const ttl = 30 * time.Second
				stdin := &ledgerInput{}
				p := newProcess(agentexec.ProcessStart{ID: "s", Stdin: stdin})
				p.WatchedOn(nil, nil, false)
				c := NewCodexConn(p, agentexec.CodexLink{Thread: "thread"}, nil)
				cache := &c.queueCache
				cache.Remember("s", []string{"old"}, time.Now().Add(-ttl))
				got, _, _, _ := c.ProjectCodexQueue("s", "thread", ttl, func() {})
				if !slices.Equal(got, []string{"old"}) {
					t.Fatal(got)
				}
				synctest.Wait()
				var req agentexec.CodexMessage
				if json.Unmarshal(stdin.Bytes(), &req) != nil || req.Method != "thread/queue/list" {
					t.Fatal("renewal must only list")
				}
				switch event {
				case "lost":
					c.Lost()
				case "handed over":
					c.HandedOver()
				case "renamed":
					p.Named("replacement")
				case "exited":
					p.Ended()
				case "expired":
					time.Sleep(codexcache.ListTimeout + time.Second) // sleep-ok: advance synctest past the wire deadline
				}
				c.Receive(agentexec.CodexMessage{ID: req.ID, Result: agentexec.CodexPayload(`{"data":[{"id":"a","input":[{"type":"text","text":"late"}]}]}`)})
				synctest.Wait()
				if texts, _, fresh := cache.Displayed("s", ttl); fresh || len(texts) > 0 {
					t.Fatalf("revived queue: %v", texts)
				}
			})
		})
	}
}

func TestQueueRestartRetiresOldProcess(t *testing.T) {
	var owner Owner
	start := func() *CodexConn {
		p := newProcess(agentexec.ProcessStart{ID: "s"})
		p.WatchedOn(nil, nil, false)
		c := NewCodexConn(p, agentexec.CodexLink{Thread: "thread"}, nil)
		owner.Register("s", "", p)
		return c
	}
	old := start()
	old.queueCache.Remember("s", []string{"old"}, time.Now())
	if !owner.DetachForRestart(old.Process(), nil, false) {
		t.Fatal("detach")
	}
	current := start()
	if got, _, _, _ := current.ProjectCodexQueue("s", "thread", time.Minute, func() {}); len(got) > 0 {
		t.Fatal(got)
	}
	current.queueCache.Remember("s", []string{"new"}, time.Now())
	old.queueCache.Remember("s", []string{"late"}, time.Now())
	old.Exited()
	owner.Forget("s", "", old.Process())
	if got, ok := old.queueCache.Cached("s", time.Now(), time.Minute); ok {
		t.Fatal(got)
	}
	if got, _, _, _ := current.ProjectCodexQueue("s", "thread", time.Minute, func() {}); !slices.Equal(got, []string{"new"}) {
		t.Fatal(got)
	}
}

// TestRapidCodexQueueVerifiedHead models the queue by ordered submission IDs.
// Every visible input has the same text, so only the identities can distinguish clicks.
func TestRapidCodexQueueVerifiedHead(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := newProcess(agentexec.ProcessStart{ID: "s"})
		p.WatchedOn(nil, nil, false)
		c := NewCodexConn(p, agentexec.CodexLink{Thread: "thread", Turn: "turn"}, nil)
		w := &pendingQueue{}
		var hold chan agentexec.CodexMessage
		c.writeMessage = func(frame []byte) error {
			var req agentexec.CodexMessage
			if err := json.Unmarshal(frame, &req); err != nil {
				return err
			}
			var result json.RawMessage
			if err := w.rpc(t.Context(), req.Method, json.RawMessage(req.Params), &result); err != nil {
				return err
			}
			reply := agentexec.CodexMessage{ID: req.ID, Result: agentexec.CodexPayload(result)}
			if hold != nil {
				hold <- reply
			} else {
				c.Receive(reply)
			}
			return nil
		}
		wait := func() {
			if done := c.QueueRefreshDone(); done != nil {
				<-done
			}
		}
		refresh := func() {
			c.RefreshQueue("thread", func() {})
			wait()
		}
		project := func(count int, verified bool) string {
			texts, rev, _, unknown := c.ProjectCodexQueue("s", "thread", time.Minute, func() {})
			if len(texts) != count || unknown == verified || (rev != "") != verified {
				rt.Fatalf("want count=%d verified=%v, got %q revision=%q unknown=%v", count, verified, texts, rev, unknown)
			}
			return rev
		}
		refresh()
		var clicks []string
		for i, fail := range rapid.SliceOfN(rapid.Bool(), 1, 4).Draw(rt, "fail first post-add read") {
			hold = make(chan agentexec.CodexMessage, 1)
			c.RefreshQueue("thread", func() {})
			var stale agentexec.CodexMessage
			select {
			case stale = <-hold:
			case <-time.After(codexcache.ListTimeout):
				rt.Fatal("timed out capturing the previous generation")
			}
			c.AppendQueuedText("same", time.Minute)
			w.entries = append(w.entries, wireEntry(fmt.Sprint(i), "same"))
			c.Receive(stale)
			wait()
			hold = nil
			project(i+1, false)
			if fail {
				w.lost = "thread/queue/list"
				refresh()
				project(0, false)
			}
			refresh()
			rev := project(i+1, true)
			if slices.Contains(clicks, rev) {
				rt.Fatalf("add %d reused a prior revision", i)
			}
			clicks = append(clicks, rev)
		}

		// Replace the head without a notification. Even when the first refusal
		// refreshes the cache, no previously displayed click can use the new ID.
		w.entries[0] = wireEntry("replacement", "same")
		for _, old := range clicks {
			if sent, err := c.SendQueuedNow(t.Context(), old); sent || refusalCode(err) != "send_now_unrecognized" ||
				len(w.steers)+len(w.writes) != 0 {
				rt.Fatalf("stale click: sent=%v err=%v steers=%v writes=%v", sent, err, w.steers, w.writes)
			}
		}
		current := project(len(clicks), true)
		if sent, err := c.SendQueuedNow(t.Context(), current); !sent || err != nil || len(w.steers) != 1 ||
			!slices.Equal(w.writes, []string{"delete"}) || codexQueueHasID(w.entries, "id-replacement") {
			rt.Fatalf("verified click: sent=%v err=%v steers=%v writes=%v", sent, err, w.steers, w.writes)
		}
	})
}
