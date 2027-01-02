package meetingcore

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCalendarQueriesAndSeriesOf(t *testing.T) {
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	ts := func(at time.Time) map[string]any { return map[string]any{"timestamp": fmt.Sprint(at.Unix())} }
	c := NewClient(nil, func(_ context.Context, userToken, _, _, path string, _, out any) error {
		if userToken != "u-owner" {
			return &stubAPIErr{code: 99991677, msg: "expired"}
		}
		switch {
		case strings.HasPrefix(path, "/open-apis/calendar/v4/calendars/primary"):
			return writeOut(map[string]any{"calendars": []any{map[string]any{"calendar": map[string]any{"calendar_id": "cal_owner"}}}}, out)
		case strings.Contains(path, "/events/instance_view"):
			return writeOut(map[string]any{"items": []any{
				map[string]any{"event_id": "ev_1", "summary": " Weekly ", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)),
					"vchat": map[string]any{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/123456789"}, "organizer_calendar_id": "cal_owner", "visibility": "private"},
				map[string]any{"event_id": "ev_cancel", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)), "status": "cancelled"},
				map[string]any{"event_id": "ev_allday", "start_time": map[string]any{"date": "2026-12-15"}, "end_time": map[string]any{"date": "2026-12-16"}},
			}}, out)
		case strings.Contains(path, "/instances?"):
			if !strings.Contains(path, "page_token=p2") {
				return writeOut(map[string]any{"has_more": true, "page_token": "p2", "items": []any{}}, out)
			}
			return writeOut(map[string]any{"has_more": false, "items": []any{
				map[string]any{"event_id": "uid-1_1765785600", "summary": "Standup", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)), "self_rsvp_status": "accept"},
			}}, out)
		default:
			if strings.Contains(path, "ev_gone") {
				return writeOut(map[string]any{"event": map[string]any{"event_id": "ev_gone", "status": "cancelled", "start_time": ts(now), "end_time": ts(now.Add(time.Hour))}}, out)
			}
			return writeOut(map[string]any{"event": map[string]any{"event_id": "ev_1", "summary": "One", "start_time": ts(now), "end_time": ts(now.Add(time.Hour))}}, out)
		}
	}, stubErrInfo)

	cal, err := c.CalendarPrimaryAsUser(t.Context(), "u-owner")
	if err != nil || cal != "cal_owner" {
		t.Fatalf("CalendarPrimaryAsUser = %q, %v", cal, err)
	}
	list, err := c.CalendarMeetingsAsUser(t.Context(), "u-owner", cal, now, now.Add(12*time.Hour))
	if err != nil || len(list) != 1 || list[0].Title() != "Weekly" || !list[0].FeishuVideo() || !list[0].OwnOrganized() || !list[0].Private() {
		t.Fatalf("CalendarMeetingsAsUser = %+v, %v", list, err)
	}
	p1, next, err := c.CalendarSeriesAsUser(t.Context(), "u-owner", cal, "uid-1_0", now, now.Add(24*time.Hour), "")
	if err != nil || len(p1) != 0 || next != "p2" {
		t.Fatalf("series page 1 = %+v %q %v", p1, next, err)
	}
	p2, next, err := c.CalendarSeriesAsUser(t.Context(), "u-owner", cal, "uid-1_0", now, now.Add(24*time.Hour), next)
	if err != nil || len(p2) != 1 || p2[0].Series() != "uid-1_0" || p2[0].RSVP() != "accept" || next != "" {
		t.Fatalf("series page 2 = %+v %q %v", p2, next, err)
	}
	if ev, ok, err := c.CalendarEventAsUser(t.Context(), "u-owner", cal, "ev_1"); err != nil || !ok || ev.Title() != "One" {
		t.Fatalf("CalendarEventAsUser = %+v, %v, %v", ev, ok, err)
	}
	if _, ok, err := c.CalendarEventAsUser(t.Context(), "u-owner", cal, "ev_gone"); err != nil || ok {
		t.Fatalf("cancelled event = %v, %v", ok, err)
	}

	for id, want := range map[string]string{
		"uid-2_0": "", "uid-2_1765785600": "uid-2_0", "plain": "", "uid_": "", "a_b_1765785600": "a_b_0", "ev_1": "",
	} {
		if got := SeriesOf(id, ""); got != want {
			t.Errorf("SeriesOf(%q) = %q, want %q", id, got, want)
		}
	}
	if got := SeriesOf("uid-4_1765785600", "other_0"); got != "other_0" {
		t.Errorf("SeriesOf exception = %q, want other_0", got)
	}
}
