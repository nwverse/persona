package devices

import (
	"context"
	"io"
	"time"
)

// The ssh install stream and the computer's own node connection share the link the hub reaches it over. Sending the
// build as fast as ssh can drain it fills the bottleneck queue: the live requests and even the 5 s ping wait behind
// bulk segments (#35787). gzip already cuts the bytes; this shapes the stream that leaves the hub.
//
// transferPacer is a token-bucket reader with an adaptive rate. It starts gently and raises the rate while ssh drains
// the stdin pipe without waiting, and backs off (keeping a share of the estimated link capacity for the live
// connection) as soon as the consumer's callback lag shows the link is the bottleneck. A fast link reaches
// deployTransferRateCeiling after the first few chunks, so the normal transfer is not slowed; a slow or loaded link
// settles below its capacity instead of queueing the whole stream. The bytes are passed through unchanged, and every
// wait stops as soon as ctx is done, so a cancel or an idle timeout returns instead of leaking a timer or goroutine.

// Variables so tests can shrink the transfer; production values are below.
var (
	// deployTransferRateCeiling is the fastest the stream is allowed to grow to. It is far above the observed good-link
	// rate (~1.5 MB/s), so a fast link is never capped by it.
	deployTransferRateCeiling int64 = 64 << 20 // bytes/s
	// deployTransferRateInitial is the rate before the first link feedback.
	deployTransferRateInitial int64 = 2 << 20 // bytes/s
	// deployTransferRateFloor keeps a struggling transfer moving; it is not a guarantee against a slower link.
	deployTransferRateFloor int64 = 256 << 10 // bytes/s
	// deployTransferBurst is the token-bucket burst: the most bytes handed over without waiting. It is bounded so the
	// first burst cannot fill a large queue on a slow link.
	deployTransferBurst int64 = 256 << 10 // bytes
	// deployTransferWarmupBytes are handed before consumer lag is used to adapt: the child's stdin pipe absorbs the
	// first chunks regardless of the network.
	deployTransferWarmupBytes int64 = 128 << 10
)

const (
	// The consumer is slower than the current rate by this factor: the link (or the loaded host) is backing up.
	transferBackpressureFactor = 1.5
	// The consumer keeps up much faster than the current rate: raise the rate.
	transferHealthyFactor = 0.5
	transferRateDecrease  = 0.5
	transferRateIncrease  = 1.5
	// On backpressure the stream is held to this share of the estimated bottleneck capacity, leaving headroom for the
	// interactive connection and its pings.
	transferCapacityShare = 0.7
)

// transferPacer wraps r and releases at most its current rate, adapting that rate to the consumer. It is driven by a
// single reader goroutine (os/exec's stdin copy), so its state needs no lock.
type transferPacer struct {
	ctx context.Context
	src io.Reader

	now   func() time.Time
	sleep func(context.Context, time.Duration) bool

	rate   float64 // bytes/s; 0 means pacing disabled
	tokens float64
	last   time.Time

	// Consumer drain measurement: handedAt is when the previous Read returned n bytes; the next entry's lag is how
	// long ssh took to call Read again after absorbing them.
	handedAt    time.Time
	handedN     int
	totalHanded int64
}

func newTransferPacer(ctx context.Context, src io.Reader) *transferPacer {
	p := &transferPacer{
		ctx:   ctx,
		src:   src,
		now:   time.Now,
		sleep: pacerWait,
	}
	if deployTransferRateCeiling <= 0 || deployTransferRateInitial <= 0 {
		p.rate = 0 // disabled: plain passthrough
		return p
	}
	p.rate = clampFloat(float64(deployTransferRateInitial),
		float64(deployTransferRateFloor), float64(deployTransferRateCeiling))
	p.tokens = float64(deployTransferBurst)
	return p
}

// pacerWait waits d or until ctx ends. It reports whether the full wait elapsed. The timer is always stopped.
func pacerWait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// refill tops the bucket up to the burst according to elapsed time since the last refill.
func (p *transferPacer) refill(now time.Time) {
	if p.last.IsZero() {
		p.last = now
		return
	}
	elapsed := now.Sub(p.last).Seconds()
	if elapsed > 0 {
		p.tokens = min(float64(deployTransferBurst), p.tokens+elapsed*p.rate)
	}
	p.last = now
}

// adapt adjusts the rate from the consumer lag observed since the previous Read returned.
func (p *transferPacer) adapt(now time.Time) {
	if p.rate <= 0 || p.handedAt.IsZero() || p.handedN <= 0 || p.totalHanded < deployTransferWarmupBytes {
		return
	}
	gap := now.Sub(p.handedAt)
	if gap <= 0 {
		return
	}
	p.rate = nextTransferRate(p.rate, gap, p.handedN,
		float64(deployTransferRateFloor), float64(deployTransferRateCeiling))
}

// nextTransferRate is the pure rate policy: back off on lag, ramp up on clear headroom, hold otherwise.
func nextTransferRate(rate float64, gap time.Duration, n int, minRate, maxRate float64) float64 {
	if rate <= 0 || n <= 0 || gap <= 0 {
		return rate
	}
	gapSec := gap.Seconds()
	expectedSec := float64(n) / rate
	switch {
	case gapSec >= transferBackpressureFactor*expectedSec:
		next := rate * transferRateDecrease
		if capacity := float64(n) / gapSec; capacity > 0 && capacity < rate {
			// Keep a share of the estimated capacity; the child pipe buffer makes this a conservative estimate.
			next = min(next, capacity*transferCapacityShare)
		}
		return clampFloat(next, minRate, maxRate)
	case gapSec <= transferHealthyFactor*expectedSec:
		return clampFloat(rate*transferRateIncrease, minRate, maxRate)
	default:
		return rate
	}
}

func (p *transferPacer) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if p.rate <= 0 {
		return p.src.Read(b)
	}
	now := p.now()
	p.adapt(now)
	for {
		p.refill(now)
		want := min(len(b), int(deployTransferBurst))
		if p.tokens >= float64(want) {
			n := min(want, int(p.tokens))
			nr, err := p.src.Read(b[:n])
			if nr > 0 {
				p.tokens -= float64(nr)
				p.handedAt = p.now()
				p.handedN = nr
				p.totalHanded += int64(nr)
			}
			return nr, err
		}
		deficit := float64(want) - p.tokens
		wait := time.Duration(deficit / p.rate * float64(time.Second))
		if wait <= 0 {
			// A sub-nanosecond deficit rounds to zero; advancing at least one nanosecond keeps the loop moving.
			wait = time.Nanosecond
		}
		if !p.sleep(p.ctx, wait) {
			return 0, p.ctx.Err()
		}
		now = p.now()
	}
}
