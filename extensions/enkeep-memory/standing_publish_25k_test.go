package main

import (
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func TestServedPublish25KMeasurements(t *testing.T) {
	if os.Getenv("ENKEEP_SERVED_25K") != "1" {
		t.Skip("set ENKEEP_SERVED_25K=1 to run the 25K memory/latency measurement")
	}
	a, c, _ := newServedPublishApp(t, 25000)
	readStart := time.Now()
	first := readServedPage(t, a, memsrc.Params{Limit: 200})
	coldMS := time.Since(readStart).Milliseconds()
	if len(first.Entries) == 0 {
		t.Fatal("empty initial page")
	}

	const reads = 12
	var readTotal time.Duration
	for i := 0; i < reads; i++ {
		start := time.Now()
		readServedPage(t, a, memsrc.Params{Limit: 200})
		readTotal += time.Since(start)
	}
	var inputTotal time.Duration
	for i := 0; i < 50; i++ {
		gen := a.memCacheGeneration()
		start := time.Now()
		s, err := a.loadServedForRead(gen, memsrc.PagePoolGeneration(), "")
		if err != nil {
			t.Fatal(err)
		}
		_ = a.servedParams(s, memsrc.Params{Limit: 200}, s.claims)
		inputTotal += time.Since(start)
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				for {
					old := peak.Load()
					if ms.HeapAlloc <= old || peak.CompareAndSwap(old, ms.HeapAlloc) {
						break
					}
				}
			}
		}
	}()
	rebuildStart := time.Now()
	publishServedState(a, c, servedPublishState(25000, "rebuild"))
	a.warmMemoryPoolForSnapshot(c.Live.Snapshot().State)
	rebuildMS := time.Since(rebuildStart).Milliseconds()
	close(stop)
	<-done
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	beforeMiB := float64(before.HeapAlloc) / (1024 * 1024)
	peakMiB := float64(peak.Load()) / (1024 * 1024)
	afterMiB := float64(after.HeapAlloc) / (1024 * 1024)
	t.Logf("METRIC served_25k cold_ms=%d read_avg_ms=%.3f input_avg_us=%.3f heap_before_mib=%.1f heap_peak_mib=%.1f heap_after_mib=%.1f rebuild_ms=%d",
		coldMS, float64(readTotal.Microseconds())/reads/1000, float64(inputTotal.Microseconds())/50,
		beforeMiB, peakMiB, afterMiB, rebuildMS)
	if after.HeapAlloc > before.HeapAlloc+20<<20 {
		t.Fatalf("steady heap grew by more than 20 MiB: before=%.1f after=%.1f", beforeMiB, afterMiB)
	}
}
