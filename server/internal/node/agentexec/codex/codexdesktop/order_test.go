package codexdesktop

import (
	"context"
	"testing"
	"testing/synctest"
)

type orderProbe struct {
	idleChats
	t *testing.T
}

func (p orderProbe) TurnState(_ context.Context, src Source) (bool, string) {
	thread := DesktopQueue.ThreadFor(src)
	if !thread.mu.TryLock() {
		p.t.Error("state lock held during turn probe")
	} else {
		thread.mu.Unlock()
	}
	return false, ""
}

func TestInOrderReleasesStateLockAndSerializesSubmissions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := NewDriver(orderProbe{t: t}, idleChats{}, t.Logf)
		a, b := NewSource(t.Name(), "a", ""), NewSource(t.Name(), "b", "")
		release := make(chan struct{})
		var order []int
		go d.InOrder(t.Context(), a, func(o Order) error {
			if !o.thread.mu.TryLock() {
				t.Error("state lock held during submission")
			} else {
				o.thread.mu.Unlock()
			}
			<-release
			order = append(order, 1)
			return nil
		})
		synctest.Wait()
		for i := 2; i <= 3; i++ {
			go d.InOrder(t.Context(), a, func(Order) error {
				order = append(order, i)
				return nil
			})
			synctest.Wait()
		}
		other := false
		d.InOrder(t.Context(), b, func(Order) error { other = true; return nil })
		if !other || len(order) != 0 {
			t.Fatal("another thread stalled or a submission overtook its predecessor")
		}
		close(release)
		synctest.Wait()
		if len(order) != 3 || order[0] != 1 || order[1] != 2 || order[2] != 3 {
			t.Fatalf("submission order = %v", order)
		}
	})
}
