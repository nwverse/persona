package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/i18n"
)

// watchStallConfig returns the embedded component settings. The four keys stay flat on the root
// Settings through the anonymous embedding; the guard's rules live in watchstall.
func watchStallConfig(v Settings) watchstall.Settings { return v.Settings }

func (s *Service) watchStallEscalateAfter(ctx context.Context) time.Duration {
	return watchstall.EscalateDuration(watchStallConfig(s.settings(ctx)))
}

func isWatchStallCause(cause string) bool { return watchstall.IsCause(cause) }

func (s *Service) setWatchStallGuard(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return watchstall.GuardOn(watchStallConfig(s.settings(ctx))) },
		"assistant.watch_stall_guard is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_watch_stall_guard", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.WatchStallGuard },
		"assistant.watch_stall_guard is %v from the next supervision pass; hit and repeated-failure watch wakes are unchanged.")
}

func (s *Service) setWatchMaxWaitMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= 0 && n <= watchstall.MaxWaitMaxMinutes },
		"assistant-settings_tool.bad_watch_max_wait_minutes", watchstall.MaxWaitMinutes(watchStallConfig(s.settings(ctx))), true,
		"assistant-settings_tool.watch_max_wait_minutes_unchanged", "assistant-settings_tool.change_watch_max_wait_minutes", false,
		func(v *Settings) **int { return &v.WatchMaxWaitMinutes }, "assistant-settings_tool.watch_max_wait_minutes_saved")
}

func (s *Service) setWatchStallAfterMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= 0 && n <= watchstall.StallAfterMaxMinutes },
		"assistant-settings_tool.bad_watch_stall_after_minutes", watchstall.StallAfterMinutes(watchStallConfig(s.settings(ctx))), true,
		"assistant-settings_tool.watch_stall_after_minutes_unchanged", "assistant-settings_tool.change_watch_stall_after_minutes", false,
		func(v *Settings) **int { return &v.WatchStallAfterMinutes }, "assistant-settings_tool.watch_stall_after_minutes_saved")
}

func (s *Service) setWatchStallEscalateMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(n int) bool { return n >= watchstall.EscalateMinMinutes && n <= watchstall.EscalateMaxMinutes },
		"assistant-settings_tool.bad_watch_stall_escalate_minutes", int(watchstall.EscalateDuration(watchStallConfig(s.settings(ctx)))/time.Minute), true,
		"assistant-settings_tool.watch_stall_escalate_minutes_unchanged", "assistant-settings_tool.change_watch_stall_escalate_minutes", false,
		func(v *Settings) **int { return &v.WatchStallEscalateMinutes }, "assistant-settings_tool.watch_stall_escalate_minutes_saved")
}

// watchStallCaseFor evaluates the active command watch of a parked task for the max-wait and
// unchanged-reading guards. It returns no case when the guard is off, the watch is stopped or has
// no successful observation yet, or neither bound is reached. Unlike the generic stuck watch this
// runs for parks whose Until is still in the future: that exemption is exactly the gap the guard fills.
func (s *Service) watchStallCaseFor(ctx context.Context, t Todo, now time.Time) (stuckCase, bool) {
	cfg := watchStallConfig(s.settings(ctx))
	if !watchstall.GuardOn(cfg) || t.Supervision == nil || t.DoneAt != nil {
		return stuckCase{}, false
	}
	p := t.Supervision.parking()
	if p == nil || p.WatchStopped || p.Evidence == nil || p.Evidence.Kind != "watch" || p.Evidence.Watch == nil {
		return stuckCase{}, false
	}
	o := p.WatchObservation
	if o == nil {
		return stuckCase{}, false
	}
	d, ok := watchstall.Evaluate(watchstall.Input{
		Config: cfg, ParkAt: p.At, Until: p.Until, Watch: *p.Evidence.Watch,
		Observation: o, Now: now,
	})
	if !ok {
		return stuckCase{}, false
	}
	return stuckCase{
		cause: d.Cause, since: d.Since, key: d.Key, minutes: int(d.Elapsed.Minutes()), detail: d.Detail,
	}, true
}
