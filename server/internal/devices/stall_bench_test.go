package devices

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// BenchmarkHalfOpenRead is a periodic read (usage.windows) on a half-open connection: the node never answers. It uses
// only what both sides of #53209 have, so the same file measures the manager before the stall gate (every read waits
// out its whole deadline, one "rpc call … result=deadline" line each) and after it (the first stallMissLimit reads
// wait, then reads are refused at once until the stall runs out). The deadline is benchHalfOpenWait here; production
// reads wait 3-30s.
//
//	go test -run '^$' -bench BenchmarkHalfOpenRead -benchtime 200x ./internal/devices/
func BenchmarkHalfOpenRead(b *testing.B) {
	const benchHalfOpenWait = 20 * time.Millisecond
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Logf: func(string, ...any) {}})
	ctx, stop := context.WithCancel(context.Background())
	b.Cleanup(stop)
	d.mu.Lock()
	d.ctx, d.got = ctx, true
	d.mu.Unlock()
	close(d.gotCh)
	d.readyOnce.Do(func() { close(d.ready) })
	m := newMachine(d, MachineConfig{ID: "m1", Kind: "ssh", SSHHost: "m1"})
	d.addEntry(m)
	m.mu.Lock()
	m.peer, m.online, m.active, m.transport = rpc.New("h", io.Discard), true, &nodePath{key: "m1"}, "ssh" // no answer ever comes
	m.mu.Unlock()
	var waited int
	b.ResetTimer()
	for b.Loop() {
		ctx, cancel := context.WithTimeout(context.Background(), benchHalfOpenWait)
		start := time.Now()
		_ = m.call(ctx, "usage.windows", map[string]any{}, nil)
		if time.Since(start) >= benchHalfOpenWait {
			waited++
		}
		cancel()
	}
	b.ReportMetric(float64(waited)/float64(b.N), "waited/op")
}
