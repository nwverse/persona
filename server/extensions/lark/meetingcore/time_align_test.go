package meetingcore

import (
	"math"
	"testing"
	"time"
)

func TestCaptionClockTimestampsAnchorAndCalibration(t *testing.T) {
	joined := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	clk := NewCaptionClock(joined)

	s, e := clk.CaptionSpan(joined.Add(5*time.Second).UnixMilli(), joined.Add(8500*time.Millisecond).UnixMilli(), joined.Add(9*time.Second))
	if s != 5.0 || e != 8.5 {
		t.Fatalf("epoch span = [%v, %v], want [5, 8.5]", s, e)
	}
	s, e = clk.CaptionSpan(1500, 4250, joined.Add(5*time.Second))
	if s != 1.5 || e != 4.25 {
		t.Fatalf("relative span = [%v, %v], want [1.5, 4.25]", s, e)
	}
	firstAudio := joined.Add(10 * time.Second)
	if !clk.SetAudioAnchor(firstAudio) || clk.SetAudioAnchor(joined.Add(30*time.Second)) {
		t.Fatal("SetAudioAnchor must take effect once")
	}
	if s, e = clk.CaptionSpan(3000, 14000, joined.Add(15*time.Second)); s != 0 || e != 4.0 {
		t.Fatalf("clamped relative span = [%v, %v], want [0, 4]", s, e)
	}

	// Median offset calibration on timestamped captions.
	c2 := NewCaptionClock(joined)
	c2.SetAudioAnchor(joined)
	caps := []CaptionSample{
		NewCaptionSample("Let us review the deployment timeline today.", joined.Add(10*time.Second).UnixMilli(), time.Time{}),
		NewCaptionSample("Alice will verify the staging rollout tomorrow.", joined.Add(25*time.Second).UnixMilli(), time.Time{}),
		NewCaptionSample("We should keep the default feature flag off.", joined.Add(40*time.Second).UnixMilli(), time.Time{}),
	}
	c2.ObserveHubLine(12.4, 15.4, "Let us review the deployment timeline today")
	c2.ObserveHubLine(27.5, 31.5, "Alice will verify the staging rollout tomorrow.")
	c2.ObserveHubLine(42.6, 46.6, "We should keep the default feature flag off!")
	if c2.MaybeCalibrate(joined.Add(2*time.Minute), caps) {
		t.Fatal("MaybeCalibrate ran before 5m")
	}
	if !c2.MaybeCalibrate(joined.Add(5*time.Minute), caps) || math.Abs(c2.OffsetSec()-2.5) > 0.01 {
		t.Fatalf("OffsetSec = %v, want ~2.5", c2.OffsetSec())
	}

	// Arrival-time final calibration stays separate from epoch-timestamped EventTimestamp.
	c3 := NewCaptionClock(joined)
	c3.SetAudioAnchor(firstAudio)
	arrCaps := []CaptionSample{
		NewCaptionSample("Let us review the deployment timeline today.", 0, firstAudio.Add(40*time.Second)),
		NewCaptionSample("Alice will verify the staging rollout tomorrow.", 0, firstAudio.Add(55*time.Second)),
		NewCaptionSample("We should keep the default feature flag off.", 0, firstAudio.Add(70*time.Second)),
	}
	c3.ObserveHubLine(5, 8, "Let us review the deployment timeline today")
	c3.ObserveHubLine(20, 24, "Alice will verify the staging rollout tomorrow.")
	c3.ObserveHubLine(35, 39, "We should keep the default feature flag off!")
	shareMs := firstAudio.Add(100 * time.Second).UnixMilli()
	before, _ := EventTimestamp(shareMs, firstAudio.Add(101*time.Second), c3, joined)
	if !c3.CalibrateFinal(joined.Add(3*time.Minute), arrCaps) || c3.OffsetSec() != 0 || math.Abs(c3.ArrivalOffsetSec()+35) > 0.01 {
		t.Fatalf("CalibrateFinal offsets = (%v, %v)", c3.OffsetSec(), c3.ArrivalOffsetSec())
	}
	after, _ := EventTimestamp(shareMs, firstAudio.Add(101*time.Second), c3, joined)
	if after != before || after != 100.0 {
		t.Fatalf("epoch EventTimestamp moved from %v to %v", before, after)
	}
	if RoundMillis(math.NaN()) != 0 || RoundMillis(math.Inf(1)) != 0 || RoundMillis(1.2346) != 1.235 {
		t.Fatal("RoundMillis mismatch")
	}
}
