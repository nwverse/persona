package devices

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// paceClock is a virtual clock for deterministic pacer tests. A wait advances it by exactly the requested duration,
// which keeps the token bucket and the adaptive rate independent of scheduling.
type paceClock struct {
	t time.Time
}

func newPaceClock() *paceClock { return &paceClock{t: time.Unix(1700000000, 0)} }

func (c *paceClock) now() time.Time { return c.t }

func (c *paceClock) wait(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	c.t = c.t.Add(d)
	return true
}

func withPaceTuning(t *testing.T, initial, ceiling, floor, burst, warmup int64) {
	t.Helper()
	oldInit, oldCeil, oldFloor, oldBurst, oldWarm := deployTransferRateInitial, deployTransferRateCeiling,
		deployTransferRateFloor, deployTransferBurst, deployTransferWarmupBytes
	deployTransferRateInitial = initial
	deployTransferRateCeiling = ceiling
	deployTransferRateFloor = floor
	deployTransferBurst = burst
	deployTransferWarmupBytes = warmup
	t.Cleanup(func() {
		deployTransferRateInitial, deployTransferRateCeiling, deployTransferRateFloor = oldInit, oldCeil, oldFloor
		deployTransferBurst, deployTransferWarmupBytes = oldBurst, oldWarm
	})
}

// A fast link must pass the bytes through unchanged with no meaningful pacing.
func TestTransferPacerPassesBytesAtBoundarySizes(t *testing.T) {
	withPaceTuning(t, 1<<30, 1<<30, 1, 1<<20, 1<<62)
	sizes := []int{0, 1, 2, 31, 32, 33, 63, 64, 65, 127, 128, 129, 4095, 4096, 4097, 256 << 10, 1 << 20}
	for _, size := range sizes {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			payload := bytes.Repeat([]byte("abcdefgh0123456789"), (size/18)+1)[:size]
			p := newTransferPacer(context.Background(), bytes.NewReader(payload))
			got, err := io.ReadAll(p)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("got %d bytes, want %d identical bytes", len(got), size)
			}
		})
	}
}

// With a fixed rate the bucket never grants faster than burst plus the refill over elapsed time, and it does wait for
// the refill once the burst is spent.
func TestTransferPacerBucketRateBound(t *testing.T) {
	const rate = 1 << 20 // 1 MiB/s
	const burst = 64 << 10
	withPaceTuning(t, rate, rate, rate, burst, 1<<62)
	const size = 1 << 20
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	start := clock.t
	got, err := io.ReadAll(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("paced bytes differ from the source")
	}
	elapsed := clock.t.Sub(start).Seconds()
	if elapsed < (float64(size)-float64(burst))/float64(rate)*0.99 {
		t.Fatalf("transfer finished in %.3fs, want at least %.3fs at %d B/s",
			elapsed, (float64(size)-float64(burst))/float64(rate), rate)
	}
	if float64(size) > float64(burst)+float64(rate)*elapsed+float64(rate)*1e-6+1 {
		t.Fatalf("granted %d bytes in %.3fs beyond burst+rate*time", size, elapsed)
	}
}

// A consumer that can drain only at capacity makes the controller back off to a share of that capacity and never
// keep growing into the bottleneck.
func TestTransferPacerBacksOffForSlowConsumer(t *testing.T) {
	const capacity = 512 << 10 // bytes/s
	withPaceTuning(t, 4<<20, 64<<20, 64<<10, 32<<10, 1)
	const size = 4 << 20
	payload := bytes.Repeat([]byte("slow-link-bytes-0123456789abcdef"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	var got bytes.Buffer
	buf := make([]byte, 32<<10)
	reads := 0
	for {
		n, err := p.Read(buf)
		got.Write(buf[:n])
		reads++
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		// Simulate ssh/network draining these n bytes at the link capacity before calling Read again.
		clock.t = clock.t.Add(time.Duration(float64(n) / float64(capacity) * float64(time.Second)))
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatal("bytes changed under slow consumer")
	}
	if p.rate > float64(capacity) {
		t.Fatalf("rate %d B/s exceeded link capacity %d", int(p.rate), capacity)
	}
	if p.rate >= 4<<20 {
		t.Fatalf("rate stayed at initial %d B/s after backpressure", int(p.rate))
	}
	if reads < 4 {
		t.Fatalf("too few reads to adapt: %d", reads)
	}
}

// A consumer with clear headroom ramps the rate up to the ceiling.
func TestTransferPacerRampsForFastConsumer(t *testing.T) {
	withPaceTuning(t, 1<<20, 64<<20, 256<<10, 32<<10, 1)
	const size = 4 << 20
	payload := bytes.Repeat([]byte("fast-link-bytes-0123456789abcdef"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	buf := make([]byte, 32<<10)
	for {
		_, err := p.Read(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		clock.t = clock.t.Add(time.Microsecond) // consumer is ready almost immediately
	}
	if p.rate != float64(deployTransferRateCeiling) {
		t.Fatalf("rate = %v, want ceiling %d", p.rate, deployTransferRateCeiling)
	}
}

// Cancel while waiting for tokens returns the context error at once and leaves no timer behind.
func TestTransferPacerCancelUnblocks(t *testing.T) {
	withPaceTuning(t, 1<<20, 1<<20, 1, 4<<10, 1<<62)
	ctx, cancel := context.WithCancel(context.Background())
	p := newTransferPacer(ctx, bytes.NewReader(make([]byte, 1<<20)))
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(p)
		done <- err
	}()
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadAll err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pacer Read did not return after cancel")
	}
}

// The pure rate policy stays within bounds and only moves in the direction the feedback warrants.
func TestNextTransferRateBoundsAndDirection(t *testing.T) {
	const minR, maxR = 256 << 10, 64 << 20
	rapid.Check(t, func(rt *rapid.T) {
		rate := rapid.Float64Range(minR, maxR).Draw(rt, "rate")
		n := rapid.IntRange(1, 1<<20).Draw(rt, "n")
		gapSec := rapid.Float64Range(1e-6, 100).Draw(rt, "gapSeconds")
		gap := time.Duration(gapSec * float64(time.Second))
		next := nextTransferRate(rate, gap, n, minR, maxR)
		if next < minR-1 || next > maxR+1 {
			rt.Fatalf("rate %v out of bounds [%v,%v]", next, minR, maxR)
		}
		expectedSec := float64(n) / rate
		switch {
		case gapSec >= transferBackpressureFactor*expectedSec:
			if next > rate+1e-6*rate+1 {
				rt.Fatalf("backpressure raised rate: %v -> %v (gap=%gs expected=%gs)", rate, next, gapSec, expectedSec)
			}
		case gapSec <= transferHealthyFactor*expectedSec:
			if next < rate-1e-6*rate-1 {
				rt.Fatalf("healthy gap lowered rate: %v -> %v (gap=%gs expected=%gs)", rate, next, gapSec, expectedSec)
			}
		}
	})
}

// Across arbitrary sizes and rates the bucket grants no more than burst plus what the rate refills, and still returns
// every source byte exactly once.
func TestTransferPacerBucketRapidProperty(t *testing.T) {
	const burst = 64 << 10
	withPaceTuning(t, 1<<20, 1<<20, 1<<20, burst, 1<<62)
	rapid.Check(t, func(rt *rapid.T) {
		rate := rapid.Float64Range(1000, 1e8).Draw(rt, "rate")
		size := rapid.IntRange(1, 2<<20).Draw(rt, "size")
		readSize := rapid.IntRange(1, burst).Draw(rt, "readSize")
		payload := make([]byte, size)
		clock := newPaceClock()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := newTransferPacer(ctx, bytes.NewReader(payload))
		p.now = clock.now
		p.sleep = clock.wait
		p.rate = rate
		p.tokens = float64(burst)

		start := clock.t
		var got bytes.Buffer
		buf := make([]byte, readSize)
		for {
			n, err := p.Read(buf)
			got.Write(buf[:n])
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				rt.Fatalf("Read: %v", err)
			}
		}
		if got.Len() != size || !bytes.Equal(got.Bytes(), payload) {
			rt.Fatalf("bytes mismatch: got %d want %d", got.Len(), size)
		}
		elapsed := clock.t.Sub(start).Seconds()
		tol := float64(rate)*1e-6 + 16
		if float64(size) > float64(burst)+rate*elapsed+tol {
			rt.Fatalf("granted %d bytes in %gs beyond burst+rate*time", size, elapsed)
		}
		if size > burst {
			wantMin := (float64(size) - float64(burst)) / rate
			if elapsed+1e-6 < wantMin {
				rt.Fatalf("finished in %gs, faster than %gs at rate %v", elapsed, wantMin, rate)
			}
		}
	})
}
