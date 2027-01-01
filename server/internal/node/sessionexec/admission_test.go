package sessionexec

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
)

type startBarrier chan struct{}

func (w startBarrier) Wait(ctx context.Context, _ string) error {
	select {
	case <-w:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Sends that wait for a start get the input in the order they came, and one that gives up keeps the order behind it.
func TestSendsWaitingForAStartKeepTheirOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sidA = "a"
		n := NewDirectory()
		start := make(startBarrier)
		ready := make(startBarrier)
		close(ready)
		entered := make(chan int, 20)
		release := make(chan struct{})
		var order []int
		var wg sync.WaitGroup
		tail := func() <-chan struct{} {
			return n.Waiting(sidA)
		}
		gone, giveUp := context.WithCancel(context.Background())
		defer giveUp()
		for i := range 20 {
			prev := tail()
			ctx := context.Background()
			if i == 7 {
				ctx = gone
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				unlock, err := n.InputTurn(ctx, sidA, start, ready)
				if err != nil {
					if i != 7 {
						t.Errorf("send %d: %v", i, err)
					}
					return
				}
				entered <- i
				<-release
				unlock()
			}()
			synctest.Wait()
			if tail() == prev {
				t.Fatalf("send %d did not enter the input order", i)
			}
			if i == 7 {
				giveUp()
			}
		}
		close(start)
		// Hold each writer until all other senders have reached a wait.
		// A second admission before release would mix two terminal inputs.
		for range 19 {
			synctest.Wait()
			if len(entered) != 1 {
				t.Fatalf("writers inside the typing lock: %d", len(entered))
			}
			order = append(order, <-entered)
			release <- struct{}{}
		}
		wg.Wait()
		want := []int{}
		for i := range 20 {
			if i != 7 {
				want = append(want, i)
			}
		}
		if !slices.Equal(order, want) {
			t.Fatalf("order %v", order)
		}
	})
}
