package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Watch stall guard defaults. They are deliberately conservative: the incident behind this feature
// waited 9.5 hours with an unchanged reading and a 12h until. Four hours max wait and 90 minutes of
// unchanged output wake the supervisor within a workday while leaving normal 1-3h replays alone.
const (
	defaultWatchMaxWait       = 4 * time.Hour
	defaultWatchStallAfter    = 90 * time.Minute
	defaultWatchEscalateMin   = 30 // same ladder as the generic stuck watch's stuckEscalateAfter
	watchMaxWaitMinMinutes    = 1
	watchMaxWaitMaxMinutes    = 1440
	watchStallAfterMinMinutes = 1
	watchStallAfterMaxMinutes = 1440
	watchStallEscalateMin     = 1
	watchStallEscalateMax     = 120
)

// watchStallGuardOn is the master switch; nil defaults to on so existing installs get the backstop.
func watchStallGuardOn(v Settings) bool {
	return v.WatchStallGuard == nil || *v.WatchStallGuard
}

func watchMaxWaitMinutesOf(v Settings) int {
	if v.WatchMaxWaitMinutes == nil {
		return int(defaultWatchMaxWait / time.Minute)
	}
	n := *v.WatchMaxWaitMinutes
	if n < 0 || n > watchMaxWaitMaxMinutes {
		return int(defaultWatchMaxWait / time.Minute)
	}
	return n
}

func watchStallAfterMinutesOf(v Settings) int {
	if v.WatchStallAfterMinutes == nil {
		return int(defaultWatchStallAfter / time.Minute)
	}
	n := *v.WatchStallAfterMinutes
	if n < 0 || n > watchStallAfterMaxMinutes {
		return int(defaultWatchStallAfter / time.Minute)
	}
	return n
}

func watchStallEscalateMinutesOf(v Settings) time.Duration {
	if v.WatchStallEscalateMinutes == nil {
		return time.Duration(defaultWatchEscalateMin) * time.Minute
	}
	n := *v.WatchStallEscalateMinutes
	if n < watchStallEscalateMin || n > watchStallEscalateMax {
		return time.Duration(defaultWatchEscalateMin) * time.Minute
	}
	return time.Duration(n) * time.Minute
}

// watchStallBounds resolves the effective max-wait and unchanged-reading bounds for one condition.
// A per-watch positive value wins; zero falls back to the setting default (a setting of zero means
// that detector is off by default); -1 switches the detector off for this watch. The returned
// durations are zero when the detector is disabled.
func watchStallBounds(v Settings, w parkWatch) (maxWait, stallAfter time.Duration) {
	switch {
	case w.MaxWaitS < 0:
	case w.MaxWaitS > 0:
		maxWait = time.Duration(w.MaxWaitS) * time.Second
	default:
		if minutes := watchMaxWaitMinutesOf(v); minutes > 0 {
			maxWait = time.Duration(minutes) * time.Minute
		}
	}
	switch {
	case w.StallAfterS < 0:
	case w.StallAfterS > 0:
		stallAfter = time.Duration(w.StallAfterS) * time.Second
	default:
		if minutes := watchStallAfterMinutesOf(v); minutes > 0 {
			stallAfter = time.Duration(minutes) * time.Minute
		}
	}
	return maxWait, stallAfter
}

func (s *Service) watchStallEscalateAfter(ctx context.Context) time.Duration {
	return watchStallEscalateMinutesOf(s.settings(ctx))
}

func (s *Service) setWatchStallGuard(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return watchStallGuardOn(s.settings(ctx)) },
		"assistant.watch_stall_guard is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_watch_stall_guard", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.WatchStallGuard },
		"assistant.watch_stall_guard is %v from the next supervision pass; hit and repeated-failure watch wakes are unchanged.")
}

func (s *Service) setWatchMaxWaitMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= 0 && n <= watchMaxWaitMaxMinutes },
		"assistant-settings_tool.bad_watch_max_wait_minutes", watchMaxWaitMinutesOf(s.settings(ctx)), true,
		"assistant-settings_tool.watch_max_wait_minutes_unchanged", "assistant-settings_tool.change_watch_max_wait_minutes", false,
		func(v *Settings) **int { return &v.WatchMaxWaitMinutes }, "assistant-settings_tool.watch_max_wait_minutes_saved")
}

func (s *Service) setWatchStallAfterMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= 0 && n <= watchStallAfterMaxMinutes },
		"assistant-settings_tool.bad_watch_stall_after_minutes", watchStallAfterMinutesOf(s.settings(ctx)), true,
		"assistant-settings_tool.watch_stall_after_minutes_unchanged", "assistant-settings_tool.change_watch_stall_after_minutes", false,
		func(v *Settings) **int { return &v.WatchStallAfterMinutes }, "assistant-settings_tool.watch_stall_after_minutes_saved")
}

func (s *Service) setWatchStallEscalateMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= watchStallEscalateMin && n <= watchStallEscalateMax },
		"assistant-settings_tool.bad_watch_stall_escalate_minutes", int(watchStallEscalateMinutesOf(s.settings(ctx))/time.Minute), true,
		"assistant-settings_tool.watch_stall_escalate_minutes_unchanged", "assistant-settings_tool.change_watch_stall_escalate_minutes", false,
		func(v *Settings) **int { return &v.WatchStallEscalateMinutes }, "assistant-settings_tool.watch_stall_escalate_minutes_saved")
}

func isWatchStallCause(cause string) bool {
	return cause == supervisequeue.StuckWatchMaxWait || cause == supervisequeue.StuckWatchUnchanged
}

// watchStallCaseFor evaluates the active command watch of a parked task for the max-wait and
// unchanged-reading guards. It returns no case when the guard is off, the watch is stopped or has no
// successful observation yet, or neither bound is reached. Unlike the generic stuck watch this runs
// for parks whose Until is still in the future: that exemption is exactly the gap the guard fills.
func (s *Service) watchStallCaseFor(ctx context.Context, t Todo, now time.Time) (stuckCase, bool) {
	cfg := s.settings(ctx)
	if !watchStallGuardOn(cfg) || t.Supervision == nil || t.DoneAt != nil {
		return stuckCase{}, false
	}
	p := t.Supervision.parking()
	if p == nil || p.WatchStopped || p.Evidence == nil || p.Evidence.Kind != "watch" || p.Evidence.Watch == nil {
		return stuckCase{}, false
	}
	// Once the park deadline arrives, parked_due owns the wake and the generic stuck watch is the
	// backstop; the stall guard only warns strictly before Until so the two ladders never double-fire.
	if !p.Until.IsZero() && !now.Before(p.Until) {
		return stuckCase{}, false
	}
	o := p.WatchObservation
	if o == nil {
		return stuckCase{}, false
	}
	w := *p.Evidence.Watch
	maxWait, stallAfter := watchStallBounds(cfg, w)
	d, ok := routinecheck.WatchStall(p.At, *o, maxWait, stallAfter, now)
	if !ok {
		return stuckCase{}, false
	}
	cause := supervisequeue.StuckWatchMaxWait
	if d.Kind == routinecheck.StallUnchanged {
		cause = supervisequeue.StuckWatchUnchanged
	}
	detail := watchStallDetail(cause, d, o)
	return stuckCase{cause: cause, since: d.Since, key: d.Key, minutes: int(d.Elapsed.Minutes()), detail: detail}, true
}

// watchStallDetail renders the supervisor-facing explanation with elapsed time, bound, overrun and
// the latest bounded reading. It is English prose carried in the supervision prompt detail; the
// digest delivery wrapper localizes its framing keys.
func watchStallDetail(cause string, d routinecheck.StallDecision, o *parkWatchObservation) string {
	var b strings.Builder
	switch cause {
	case supervisequeue.StuckWatchUnchanged:
		fmt.Fprintf(&b, "The watch reading stayed unchanged for %s (limit %s).", d.Elapsed.Round(time.Minute), d.Expected.Round(time.Minute))
	default:
		fmt.Fprintf(&b, "The watch has waited %s past its maximum wait of %s.", d.Elapsed.Round(time.Minute), d.Expected.Round(time.Minute))
	}
	if o != nil {
		if summary := clip(oneLine(o.Result.Summary), 300); summary != "" {
			fmt.Fprintf(&b, " Latest reading: %s", summary)
		} else if reason := clip(oneLine(o.Result.Reason), 200); reason != "" {
			fmt.Fprintf(&b, " Latest reading: %s", reason)
		}
		if !o.CheckedAt.IsZero() {
			fmt.Fprintf(&b, " (checked %s).", o.CheckedAt.Format(time.RFC3339))
		}
	}
	b.WriteString(" Check the external job, repark with a longer bound, change the command, or stop the watch.")
	return b.String()
}
