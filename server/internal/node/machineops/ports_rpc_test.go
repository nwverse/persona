package machineops

import (
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

type blockingLinks struct {
	endEntered chan struct{}
	endRelease chan struct{}
	opened     atomic.Int32
}

func (b *blockingLinks) Get(string) screenport.Session { return nil }

func (b *blockingLinks) Open(_ string, rfb io.ReadWriteCloser) io.ReadWriteCloser {
	b.opened.Add(1)
	return rfb
}

func (b *blockingLinks) EndAll() {
	close(b.endEntered)
	<-b.endRelease
}

func (b *blockingLinks) Len() int { return int(b.opened.Load()) }

func TestScreenLinksOpenSerializesWithEndAll(t *testing.T) {
	raw := &blockingLinks{
		endEntered: make(chan struct{}),
		endRelease: make(chan struct{}),
	}
	var gate ScreenLinks
	gate.Set(raw)
	var on atomic.Bool
	on.Store(true)

	endDone := make(chan struct{})
	go func() {
		defer close(endDone)
		on.Store(false)
		gate.EndAll()
	}()
	<-raw.endEntered

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	openDone := make(chan bool, 1)
	go func() {
		_, ok := gate.Open(on.Load, "pair-1", a)
		openDone <- ok
	}()

	close(raw.endRelease)
	<-endDone
	if ok := <-openDone; ok || raw.opened.Load() != 0 {
		t.Fatalf("Open admitted after EndAll: ok=%v opened=%d", ok, raw.opened.Load())
	}
}
