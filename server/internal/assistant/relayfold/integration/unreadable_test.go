package integration_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ids are those of the notices the owner got that say what of an approval result.
func (r *rig) ids(what string) (ids []string) {
	r.node.set(func() {
		for _, p := range r.node.pushes {
			if strings.HasPrefix(p.Notification.ID, "approval_"+what+"_") {
				ids = append(ids, p.Notification.ID)
			}
		}
	})
	return ids
}
func (r *rig) noticed(what string) int { return len(r.ids(what)) }

// lostResult sends an approval result whose answer is lost to a conversation that cannot be read from then on.
func (r *rig) lostResult() {
	r.t.Helper()
	r.approval(mark)
	r.sendsLost()
}

func (r *rig) sendsLost() {
	r.t.Helper()
	r.node.status("side", "working")
	r.node.set(func() {
		r.node.unread = true
		r.node.onTaken = func(string, string) error { return rpc.ErrClosed }
	})
	r.start().run()
	r.waitFor("the result to be queued", func() bool { return len(r.queued("side")) == 1 })
	r.node.status("side", "idle")
	r.pass(0)
}

func (r *rig) minutes(n int) {
	for range n {
		r.pass(time.Minute)
	}
}

// keptWaiting wants the result sent once and still queued, and the owner told times times, always with the same id.
func (r *rig) keptWaiting(when string, times int) {
	r.t.Helper()
	ids := r.ids("unreadable")
	if n, left, over := r.node.arrived("side", mark), len(r.queued("side")), r.noticed("unconfirmed"); n != 1 || left != 1 || over != 0 || len(ids) != times || len(slices.Compact(ids)) > 1 {
		r.t.Fatalf("%s: arrived %d, queued %d, told that it is over %d time(s), that it is looked for %v; want 1, 1, 0 and %d", when, n, left, over, ids, times)
	}
}

// readable has everything work again, and wants the result settled with nobody told anything more.
func (r *rig) readable(told int) {
	r.t.Helper()
	r.node.set(func() { r.node.unread, r.node.away = false, false })
	r.node.status("side", "idle")
	r.minutes(5)
	if n, left, now, over := r.node.arrived("side", mark), len(r.queued("side")), r.noticed("unreadable"), r.noticed("unconfirmed"); n != 1 || left != 0 || now != told || over != 0 {
		r.t.Fatalf("readable again: arrived %d, queued %d, told %d and %d time(s); want 1, 0, %d and 0", n, left, now, over, told)
	}
}

// Nobody can say whether the one send of an approval result arrived. It waits, and the owner hears of that once.
func TestApprovalResultUnreadable(t *testing.T) {
	needsRunner(t)
	for name, test := range map[string]func(*rig){
		"for hours": func(r *rig) {
			r.minutes(9)
			r.keptWaiting("before the limit", 0)
			r.minutes(6)
			r.keptWaiting("after the limit", 1)
			r.minutes(120)
			r.keptWaiting("two hours later", 1)
			r.readable(1)
		},
		"restarts before and after it is told": func(r *rig) {
			r.minutes(6)
			r.p.kill()
			r.start().run()
			r.minutes(9)
			r.keptWaiting("after the limit", 1)
			r.p.kill()
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", 1)
			r.readable(1)
		},
		"the save that notes it is refused": func(r *rig) {
			r.p.onSave(r.failSave(kind{to: "side"}, saveRefused, r.failsOnce(notesTold)))
			r.minutes(30)
			r.keptWaiting("the save was tried again", 1)
			r.p.kill()
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", 1)
			r.readable(1)
		},
		"readable again before the limit": func(r *rig) {
			r.minutes(8)
			r.readable(0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.lostResult()
				test(r)
			})
		})
	}
	// Stopped before that save, the next manager does not know that it was told. It may tell it again, as the same notice.
	t.Run("stopped before the save that notes it", func(t *testing.T) {
		layouts(t, func(t *testing.T) {
			r := newRig(t)
			r.lostResult()
			r.p.onSave(r.failSave(kind{to: "side"}, saveCut, notesTold))
			for range 30 {
				if r.pass(time.Minute); r.p.dead.Load() {
					break
				}
			}
			before := r.noticed("unreadable")
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", before+1)
			r.readable(before + 1)
		})
	})
}

// notesTold: a save of the queue that says that the owner was told.
func notesTold(value any) bool {
	raw, _ := json.Marshal(value)
	return queues(value) && strings.Contains(string(raw), "unreadable_told")
}

// The result did arrive: its Agent runs the approved call while the transcript is asked for that would have the owner told.
// That takes the result out of the queue, so nobody looks for it any more, and the owner is not told so.
func TestApprovalResultUsedWhileRead(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		r.fleet = true
		call := proto.Interaction{ID: "ix_1", MachineID: "server", SessionID: "side", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Terminal",
			ToolInput: json.RawMessage(`{"command":"make"}`), Cwd: "/home/drill/.persona/assistant", ExecutionCwd: "/home/drill/.persona/assistant", Detachable: true}
		print, err := commandgate.Fingerprint(call)
		if err != nil {
			t.Fatal(err)
		}
		digest, ok := commandgate.StoredFingerprintDigest(print)
		if !ok {
			t.Fatal("no digest of the call")
		}
		at := time.Now().UTC().Add(-time.Minute)
		r.seed("assistant.detached_approval_grants", map[string]any{"ix_1": map[string]any{"fingerprint": print, "created_at": at, "expires_at": at.Add(time.Hour)}})
		r.approvalOf(mark, map[string]any{"continuation": true, "fingerprint": digest})
		r.sendsLost()
		var once sync.Once
		var used proto.Resolution
		sent := r.clock.Now()
		r.node.set(func() {
			r.node.onRead = func() {
				if r.clock.Now().Sub(sent) < 10*time.Minute {
					return
				}
				once.Do(func() {
					again := call
					again.ID, again.ContinueApprovalID = "ix_2", "ix_1"
					reply, err := r.p.nodeRequest(t.Context(), "interaction.create", map[string]any{"interaction": again})
					if used, _ = reply.(proto.Resolution); err != nil {
						t.Errorf("the approved call: %v", err)
					}
				})
			}
		})
		r.minutes(9)
		r.keptWaiting("before the limit", 0)
		r.minutes(21)
		if used.Allow == nil || !*used.Allow || len(r.queued("side")) != 0 {
			t.Fatalf("the approved call was answered %+v, still queued %d; want it allowed and nothing queued", used, len(r.queued("side")))
		}
		if now, over := r.noticed("unreadable"), r.noticed("unconfirmed"); now != 0 || over != 0 {
			t.Fatalf("the owner was told %d and %d time(s) of a result that was used; want 0 and 0", now, over)
		}
	})
}

// While the transcript is asked for that would have the owner told, another manager takes their answer back, or puts another
// one in its place under the same id. The note belongs to neither, and the owner is not told of the answer that is gone.
func TestOwnerAnswerChangedWhileRead(t *testing.T) {
	const corrected = "the owner says to wait"
	for name, change := range map[string]func(queue []relay.Message) []relay.Message{
		"left alone": nil, // the read is the one the owner is told after
		"taken back": func([]relay.Message) []relay.Message { return nil },
		"another one": func(queue []relay.Message) []relay.Message {
			queue[0].OnceID, queue[0].Text = relay.MessageID("side", queue[0]), corrected
			queue[0].ClearAttemptState()
			return queue
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.begin(questionAnswer)
			var tried atomic.Pointer[time.Time]
			r.node.set(func() {
				r.node.unread = true
				r.node.onSend = func(string, string) bool {
					now := r.clock.Now()
					tried.CompareAndSwap(nil, &now)
					return false
				}
			})
			questionAnswer.send(r)
			r.waitFor("the answer is queued", func() bool { return len(r.queued("side")) == 1 })
			r.node.status("side", "idle")
			var changed atomic.Bool
			r.node.set(func() {
				r.node.onRead = func() {
					if first := tried.Load(); first == nil || r.clock.Now().Sub(*first) <= relay.QueuedMaxWait || !changed.CompareAndSwap(false, true) { // the read that would have the owner told
						return
					}
					if change != nil {
						r.rewrite(change)
						r.p.svc.UserSpoke(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "conv_main"}) // a save, which finds what the other one wrote
					}
				}
			})
			for i := 0; i < 60 && !changed.Load(); i++ {
				r.pass(20 * time.Second)
			}
			if !changed.Load() {
				t.Fatal("the transcript was not asked for after the limit")
			}
			ids, _ := r.answerUnreadableIDs()
			if change == nil {
				if len(ids) != 1 {
					t.Fatalf("the owner is told %v of an answer that is still there", ids)
				}
				return
			}
			if len(ids) != 0 {
				t.Fatalf("the owner is told of an answer that is gone: %v", ids)
			}
			r.node.set(func() { r.node.unread, r.node.onSend = false, nil })
			r.recover("side", 10*time.Minute)
			want := map[string]int{"another one": 1}[name]
			if n, old := r.node.arrived("side", corrected), r.node.arrived("side", mark); n != want || old != 0 || len(r.queued("side")) != 0 {
				t.Fatalf("the new answer arrived %d time(s) and the old one %d, %d queued; want %d, 0 and 0", n, old, len(r.queued("side")), want)
			}
			if ids, _ := r.answerUnreadableIDs(); len(ids) != 0 {
				t.Fatalf("the owner is told later: %v", ids)
			}
		})
	}
}

// The time a computer was offline does not make one failed read the last one.
func TestApprovalResultOffline(t *testing.T) {
	needsRunner(t)
	for _, status := range []string{"offline", "idle"} { // idle: the list does not know yet
		t.Run("listed "+status, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.lostResult()
				r.node.set(func() { r.node.away = true })
				r.node.status("side", status)
				r.minutes(40)
				r.keptWaiting("offline", 0)
				r.node.set(func() { r.node.away = false }) // there again, and its transcript is not loaded yet
				r.node.status("side", "idle")
				reads := func() (n int) { r.node.set(func() { n = r.node.reads }); return n }
				before := reads()
				for i := 0; i < 100 && reads() == before; i++ {
					r.pass(5 * time.Second)
				}
				if reads() == before {
					t.Fatal("the transcript was not looked at again")
				}
				r.keptWaiting("after one failed read", 0)
				r.readable(0)
			})
		})
	}
}

// answerUnreadableIDs copies the owner-answer notices under the node lock and returns their ids and related keys.
func (r *rig) answerUnreadableIDs() (ids, keys []string) {
	r.node.set(func() {
		for _, p := range r.node.pushes {
			if strings.HasPrefix(p.Notification.ID, "answer_unreadable_") {
				ids = append(ids, p.Notification.ID)
				keys = append(keys, p.Notification.RelatedKey)
			}
		}
	})
	return ids, keys
}

// TestOwnerAnswerUnreadable: an owner card answer whose history cannot be read is kept and the owner is told once that
// confirmation is pending. The notice is independent of approval notices; after reads recover, a received answer is
// confirmed and a never-received one is sent once normally.
func TestOwnerAnswerUnreadable(t *testing.T) {
	for _, cell := range []string{"received without receipt", "never received"} {
		t.Run(cell, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				k := questionAnswer
				var attempts atomic.Int64
				r.begin(k)
				r.node.set(func() {
					r.node.unread = true
					r.node.onSend = func(session, _ string) bool {
						if session == "side" {
							attempts.Add(1)
						}
						return cell == "received without receipt"
					}
					if cell == "received without receipt" {
						r.node.onTaken = func(string, string) error { return rpc.ErrClosed }
					}
				})
				k.send(r)
				r.waitFor("the answer is queued", func() bool { return len(r.queued("side")) == 1 })
				from := r.seen

				r.node.status("side", "idle")
				r.pass(0)
				r.minutes(9)
				if ids, _ := r.answerUnreadableIDs(); len(ids) != 0 {
					t.Fatalf("no answer notice before ten minutes, got %v", ids)
				}
				r.minutes(6)
				ids, keys := r.answerUnreadableIDs()
				sum := sha256.Sum256([]byte("side\x00" + from))
				digest := hex.EncodeToString(sum[:8])
				wantID := "answer_unreadable_" + digest
				wantKey := "answer.unreadable." + digest
				if len(ids) != 1 || ids[0] != wantID {
					t.Fatalf("answer notices = %v, want %s once", ids, wantID)
				}
				if len(keys) != 1 || keys[0] != wantKey {
					t.Fatalf("related keys = %v, want %s", keys, wantKey)
				}
				if left := len(r.queued("side")); left != 1 {
					t.Fatalf("queue = %d while unreadable, want 1", left)
				}
				if attempts.Load() != 1 {
					t.Fatalf("send attempts = %d, want 1", attempts.Load())
				}

				r.minutes(180)
				if ids, _ := r.answerUnreadableIDs(); len(ids) != 1 {
					t.Fatalf("after three hours notices = %v, want the same one", ids)
				}

				// The told mark is saved with the queue, so a restart does not repeat it.
				r.p.kill()
				r.start().run()
				r.minutes(30)
				if ids, _ := r.answerUnreadableIDs(); len(ids) != 1 {
					t.Fatalf("after restart notices = %v, want the same one", ids)
				}

				r.node.set(func() {
					r.node.unread = false
					r.node.onSend = nil
					r.node.onTaken = nil
				})
				r.node.status("side", "idle")
				r.recover("side", 10*time.Minute)
				if arrived := r.node.arrived("side", mark); arrived != 1 {
					t.Fatalf("arrived %d time(s), want 1", arrived)
				}
				if left := len(r.queued("side")); left != 0 {
					t.Fatalf("queue = %d after recovery, want 0", left)
				}
				if ids, _ := r.answerUnreadableIDs(); len(ids) != 1 {
					t.Fatalf("recovery added notices %v", ids)
				}
			})
		})
	}
}
