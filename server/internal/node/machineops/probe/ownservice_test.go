package probe

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestOwnServiceAbandonedRefresh(t *testing.T) {
	for _, tc := range []struct {
		name           string
		before, during bool
		wantErr        error
		wantCalls      int
	}{
		{"already canceled", true, false, context.Canceled, 0},
		{"canceled during probe", false, true, context.Canceled, 1},
		{"deadline during probe", false, false, context.DeadlineExceeded, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				old := proto.OwnServiceState{Agent: "codex", Known: true, Own: true, Via: "login"}
				at := time.Now().Add(-11 * time.Minute)
				cache := OwnServiceCache{entries: map[string]*ownServiceEntry{"key": {state: old, at: at}}}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if tc.before {
					cancel()
				}
				calls := 0
				got := cache.Lookup(ctx, "key", old.Agent, func(ctx context.Context, agent string) proto.OwnServiceState {
					calls++
					if tc.during {
						cancel()
					}
					<-ctx.Done()
					return proto.OwnServiceState{Agent: agent}
				})
				if calls != tc.wantCalls || ctx.Err() != tc.wantErr {
					t.Fatalf("calls=%d err=%v", calls, ctx.Err())
				}
				if entry := cache.entries["key"]; got != old || entry.state != old || entry.at != at {
					t.Fatalf("got %+v, cached %+v, want %+v at %v", got, entry, old, at)
				}
				next := proto.OwnServiceState{Agent: old.Agent, Known: true}
				if got := cache.Lookup(t.Context(), "key", old.Agent, func(context.Context, string) proto.OwnServiceState { return next }); got != next {
					t.Fatalf("next live read got %+v, want a new probe returning %+v", got, next)
				}
			})
		})
	}
}

func TestOwnServiceLiveAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache OwnServiceCache
		known := proto.OwnServiceState{Agent: "codex", Known: true, Own: true, Via: "launcher"}
		unknown := proto.OwnServiceState{Agent: known.Agent}
		calls := 0
		read := func(answer, want proto.OwnServiceState, count int) {
			t.Helper()
			got := cache.Lookup(t.Context(), "key", known.Agent, func(context.Context, string) proto.OwnServiceState {
				calls++
				return answer
			})
			if got != want || calls != count {
				t.Fatalf("got %+v after %d probes, want %+v after %d", got, calls, want, count)
			}
		}
		read(known, known, 1)
		<-time.After(10*time.Minute - time.Nanosecond)
		read(unknown, known, 1)
		<-time.After(time.Nanosecond)
		read(unknown, unknown, 2)
		<-time.After(time.Minute - time.Nanosecond)
		read(known, unknown, 2)
		<-time.After(time.Nanosecond)
		read(known, known, 3)
	})
}

// Of two overlapping refreshes, only the first live completion may publish.
// A canceled completion leaves the previous answer eligible for a retry.
func TestOwnServiceConcurrentRefresh(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cancelFast := rapid.Bool().Draw(rt, "cancelFast")
		cancelSlow := rapid.Bool().Draw(rt, "cancelSlow")
		fast := proto.OwnServiceState{Agent: "codex", Known: true, Own: true, Via: "login"}
		slow := proto.OwnServiceState{Agent: fast.Agent}
		old := proto.OwnServiceState{Agent: fast.Agent, Known: true}
		want, at := old, time.Now().Add(-11*time.Minute)
		cache := OwnServiceCache{entries: map[string]*ownServiceEntry{"key": {state: old, at: at}}}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		started, release := make(chan struct{}), make(chan struct{})
		done := make(chan proto.OwnServiceState, 1)
		go func() {
			done <- cache.Lookup(ctx, "key", slow.Agent, func(context.Context, string) proto.OwnServiceState {
				close(started)
				<-release
				return slow
			})
		}()
		<-started
		other, cancel := context.WithCancel(t.Context())
		defer cancel()
		cache.Lookup(other, "key", fast.Agent, func(context.Context, string) proto.OwnServiceState {
			if cancelFast {
				cancel()
			}
			return fast
		})
		if !cancelFast {
			want, at = fast, cache.entries["key"].at
		}
		if cancelSlow {
			stop()
		}
		close(release)
		got := <-done
		entry := cache.entries["key"]
		if cancelFast && !cancelSlow {
			if got != slow || entry.state != slow || !entry.at.After(at) {
				rt.Fatalf("remaining live refresh returned %+v, cached %+v, want a fresh %+v", got, entry, slow)
			}
			return
		}
		if got != want || entry.state != want || entry.at != at {
			rt.Fatalf("late reader got %+v, cached %+v, want %+v at %v", got, entry, want, at)
		}
	})
}
