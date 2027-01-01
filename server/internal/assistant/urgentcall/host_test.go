package urgentcall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeHost is the component's Host in its tests: the platform's fake, and no hub, card, track or chat channel behind
// it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("urgentcall test: not faked")

func (fakeHost) Presence(context.Context, time.Time, string) assistantwire.UrgentCallPresence {
	return assistantwire.UrgentCallPresence{}
}

func (fakeHost) MainConversation(context.Context) (machine, conversation string) { return "", "" }

func (fakeHost) PendingIx(string) (proto.Interaction, bool) { return proto.Interaction{}, false }

func (fakeHost) PushResult(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, errNoFake
}

func (fakeHost) RedactNotice(_ context.Context, _, title, body string) (string, string, NoticeRedaction) {
	return title, body, NoticeUnredacted
}

func (fakeHost) SyncChannels(ChannelSyncKind, string, string, string, string) {}

func (fakeHost) WorkEvent(string, string, string, map[string]any) {}

func TestAppointmentReviewCompatibility(t *testing.T) {
	const review assistantwire.WeeklyReviewID = "2026-W49"
	now := time.Now()
	legacy := NewReviewCall(review, "Meeting", "Review", now)
	booked := NewAppointmentCall(review, "Meeting", now)
	if legacy.Matter == booked.Matter || booked.Attempt != 1 || booked.Step != StepRingTimeout {
		t.Fatalf("not an independent one-shot meeting: %+v", booked)
	}
	for _, call := range []db.UrgentCall{legacy, booked} {
		view := urgentCallView(call)
		if view["kind"] != assistantwire.UrgentCallKindReview || view["review"] != review || view["max_seconds"] != 600 {
			t.Fatalf("incompatible review call: %+v", view)
		}
	}
}

type meetingStore struct {
	CallStore
	call db.UrgentCall
}

func (store *meetingStore) UrgentCall(context.Context, string) (db.UrgentCall, bool, error) {
	return store.call, true, nil
}

func (store *meetingStore) UpdateUrgentCall(_ context.Context, call db.UrgentCall) (bool, error) {
	store.call = call
	return true, nil
}

type meetingHost struct {
	fakeHost
	pushes int
}

func (host *meetingHost) PushResult(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	host.pushes++
	return assistantwire.NotifyResult{}, nil
}

func TestAppointmentCallsDoNotEscalate(test *testing.T) {
	now := time.Now()
	call := NewExtensionAppointmentCall(db.TodoAppointment{Owner: assistantwire.AppointmentInstallation{Extension: "sample"}, Binding: "opaque", Title: "Planning"}, now)
	view := urgentCallView(call)
	if call.Why != WhyAppointment || call.Matter != "appointment:sample:opaque" || view["kind"] != nil || view["review"] != nil || view["max_seconds"] != nil {
		test.Fatalf("unexpected appointment identity: %+v", view)
	}
	host := &meetingHost{fakeHost: fakeHost{platformtest.NewBase(test)}}
	component := New(host)
	for _, meeting := range []db.UrgentCall{call, NewAppointmentCall("2026-W49", "Meeting", now)} {
		for _, state := range []string{CallMissed, CallDeclined} {
			store := &meetingStore{call: meeting}
			next, err := component.reportCall(test.Context(), store, meeting.ID, callReport{state: state}, now)
			if err != nil || next.State != state || next.Step != "" || next.NextAt != nil || host.pushes != 0 || urgentCounted(next) {
				test.Fatalf("meeting escalated: %+v, pushes=%d, err=%v", next, host.pushes, err)
			}
		}
	}
	urgent := db.UrgentCall{ID: "urgent", Why: WhyRule, State: CallRinging, Attempt: 1}
	store := &meetingStore{call: urgent}
	component.urgentMissed(test.Context(), store, urgent, now)
	if !urgentCounted(urgent) || store.call.Step != StepRetry || store.call.NextAt == nil {
		test.Fatalf("urgent retry lost: %+v", store.call)
	}
	store.call = urgent
	if _, err := component.reportCall(test.Context(), store, urgent.ID, callReport{state: CallDeclined}, now); err != nil || host.pushes != 1 {
		test.Fatalf("urgent push lost: pushes=%d, err=%v", host.pushes, err)
	}
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its routes are
// the six the apps call.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"GET /api/v1/assistant/urgent-call", "PUT /api/v1/assistant/urgent-call",
		"POST /api/v1/assistant/urgent-call/test", "POST /api/v1/assistant/urgent-call/undo-tighten",
		"GET /api/v1/assistant/calls", "GET /api/v1/assistant/calls/{id}",
		"POST /api/v1/assistant/calls/{id}/state", "POST /api/v1/assistant/calls/{id}/feedback"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}

type fakeNorthStar struct {
	noted    int
	notifies []string
}

func (n *fakeNorthStar) RecordingNoted() { n.noted++ }

func (n *fakeNorthStar) RecordNotify(_ context.Context, machine, session, missed string) {
	n.notifies = append(n.notifies, machine+"/"+session+"/"+missed)
}

type redactingHost struct {
	fakeHost
	store        platform.Store
	redaction    NoticeRedaction
	redTitle     string
	redBody      string
	pushes       []assistantwire.Notification
	syncedKinds  []ChannelSyncKind
	syncedTitles []string
}

func (h *redactingHost) Store() platform.Store { return h.store }

func (h *redactingHost) PushResult(_ context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	h.pushes = append(h.pushes, n)
	devs := 1
	return assistantwire.NotifyResult{Devices: &devs}, nil
}

func (h *redactingHost) RedactNotice(_ context.Context, _, title, body string) (string, string, NoticeRedaction) {
	if h.redaction == NoticeUnredacted {
		return title, body, NoticeUnredacted
	}
	return h.redTitle, h.redBody, h.redaction
}

func (h *redactingHost) SyncChannels(kind ChannelSyncKind, _, _, title, _ string) {
	h.syncedKinds = append(h.syncedKinds, kind)
	h.syncedTitles = append(h.syncedTitles, title)
}

func TestNilCollaboratorsAreSafe(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	t.Run("nil_and_nil_returning_options_never_panic", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := &fakeStoreWithCalls{Store: base.Store(), memCallStore: newMemCallStore()}
		h := &redactingHost{fakeHost: fakeHost{base}, store: st}

		// Both omitted options and options whose readers return nil must stay nil-safe.
		for _, tc := range []struct {
			name string
			opts []Option
		}{
			{"none", nil},
			{"nil_option_and_nil_fns", []Option{nil, WithNorthStar(nil), WithJustMeNow(nil), WithRinger(nil), WithReviewCallLive(nil), WithToolsChanged(nil)}},
			{"nil_returning_readers", []Option{
				WithNorthStar(func() NorthStarRecorder { return nil }),
				WithRinger(func() CallRinger { return nil }),
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := New(h, tc.opts...)
				// Tool exercises justMeNow, northStarNoted, recordNotify, SyncChannels(ChannelSyncCopied).
				args, _ := json.Marshal(map[string]any{
					"title": "Server down",
					"body":  "Primary database stopped responding",
					"why":   WhyRule,
					"rule":  urgentAgentDisaster,
				})
				out, err := c.Tool(ctx, "mac", "conv-1", args)
				if err != nil || !strings.Contains(out, SkipOff) {
					t.Fatalf("Tool() = (%q, %v), want SkipOff fallback", out, err)
				}
				// RingNew exercises ringer() and northStarNoted().
				call := NewReviewCall("2026-W50", "Weekly review", "Review", now)
				res, err := c.RingNew(ctx, st, &call, now)
				if err != nil || res.Devices != 0 || res.Reason != assistantwire.CallNoPhone {
					t.Fatalf("RingNew() = (%+v, %v), want no-phone result", res, err)
				}
				// postUrgentCallState on a review call exercises reviewCallLive().
				call.State = CallRinging
				_ = st.InsertUrgentCall(ctx, call)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/calls/"+call.ID+"/state", bytes.NewBufferString(`{"state":"answered"}`))
				req.SetPathValue("id", call.ID)
				req.Header.Set(extwire.HeaderDevice, "dev-1")
				w := httptest.NewRecorder()
				c.postUrgentCallState(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("postUrgentCallState status = %d, body = %s", w.Code, w.Body.String())
				}
				// putUrgentSettings toggling Enabled exercises toolsChanged().
				putReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", bytes.NewBufferString(`{"enabled":true,"daily_cap":3,"retry_minutes":3,"rules":[]}`))
				putW := httptest.NewRecorder()
				c.putUrgentSettings(putW, putReq)
				if putW.Code != http.StatusOK {
					t.Fatalf("putUrgentSettings status = %d, body = %s", putW.Code, putW.Body.String())
				}
				// Reset settings to off for the next subtest.
				offReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", bytes.NewBufferString(`{"enabled":false,"daily_cap":3,"retry_minutes":3,"rules":[]}`))
				offW := httptest.NewRecorder()
				c.putUrgentSettings(offW, offReq)
			})
		}
	})

	t.Run("wired_collaborators_and_consolidated_host_methods", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := &fakeStoreWithCalls{Store: base.Store(), memCallStore: newMemCallStore()}
		h := &redactingHost{
			fakeHost:  fakeHost{base},
			store:     st,
			redaction: NoticeWordRedacted,
			redTitle:  "New message",
			redBody:   "Open Persona to view",
		}
		ns := &fakeNorthStar{}
		ringer := &fakeRinger{devices: 1}
		var justMeCalls int
		var liveDevice wireids.DeviceID
		var liveState string
		var toolsChanged int

		c := New(h,
			WithNorthStar(func() NorthStarRecorder { return ns }),
			WithJustMeNow(func(machine, session string) bool {
				justMeCalls++
				return session == "private-turn"
			}),
			WithRinger(func() CallRinger { return ringer }),
			WithReviewCallLive(func(_ context.Context, _ db.UrgentCall, state string, device wireids.DeviceID, _ time.Time) {
				liveState, liveDevice = state, device
			}),
			WithToolsChanged(func() { toolsChanged++ }),
		)

		// JustMeNow short-circuits Tool before pushing or syncing channels.
		args, _ := json.Marshal(map[string]any{"title": "Secret", "body": "Details", "why": WhyRule, "rule": urgentHarm})
		out, err := c.Tool(ctx, "mac", "private-turn", args)
		if err != nil || out == "" || justMeCalls != 1 || len(h.pushes) != 0 {
			t.Fatalf("JustMeNow short-circuit failed: out=%q err=%v calls=%d pushes=%d", out, err, justMeCalls, len(h.pushes))
		}

		// Word-redacted notice preserves original title in RelatedKey matter key, replaces Title/Body,
		// triggers NorthStar + RecordNotify + SyncChannels(ChannelSyncCopied).
		out, err = c.Tool(ctx, "mac", "conv-word", args)
		if err != nil || !strings.Contains(out, SkipOff) {
			t.Fatalf("word-redacted Tool() = (%q, %v)", out, err)
		}
		if len(h.pushes) != 1 || h.pushes[0].Title != "New message" || h.pushes[0].RelatedKey != "urgent:title:secret" {
			t.Fatalf("word-redacted push = %+v, want redacted title with original matter key", h.pushes)
		}
		if ns.noted != 1 || len(ns.notifies) != 1 || len(h.syncedKinds) != 1 || h.syncedKinds[0] != ChannelSyncCopied {
			t.Fatalf("fallback collaborators: ns=%+v synced=%v", ns, h.syncedKinds)
		}

		// Track-redacted notice uses redacted title for matter key as well.
		h.redaction = NoticeTrackRedacted
		if _, err := c.Tool(ctx, "mac", "conv-track", args); err != nil {
			t.Fatalf("track-redacted Tool(): %v", err)
		}
		if len(h.pushes) != 2 || h.pushes[1].RelatedKey != "urgent:title:new message" {
			t.Fatalf("track-redacted push = %+v, want redacted matter key", h.pushes[1])
		}

		// urgentPush uses ChannelSyncPushed.
		c.urgentPush(ctx, db.UrgentCall{ID: "c1", MachineID: "mac", Conversation: "conv-1"}, "Missed", "Body")
		if got := h.syncedKinds[len(h.syncedKinds)-1]; got != ChannelSyncPushed {
			t.Fatalf("urgentPush sync kind = %v, want ChannelSyncPushed", got)
		}

		// ReviewCallLive fires on review call state update.
		call := NewReviewCall("2026-W51", "Review", "Topic", now)
		if _, err := c.RingNew(ctx, st, &call, now); err != nil {
			t.Fatalf("RingNew: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/calls/"+call.ID+"/state", bytes.NewBufferString(`{"state":"answered"}`))
		req.SetPathValue("id", call.ID)
		req.Header.Set(extwire.HeaderDevice, "dev-42")
		w := httptest.NewRecorder()
		c.postUrgentCallState(w, req)
		if w.Code != http.StatusOK || liveState != CallAnswered || liveDevice != "dev-42" {
			t.Fatalf("reviewCallLive = (%q, %q) status=%d", liveState, liveDevice, w.Code)
		}

		// ToolsChanged fires when Enabled flips.
		putReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", bytes.NewBufferString(`{"enabled":true,"daily_cap":3,"retry_minutes":3,"rules":[]}`))
		putW := httptest.NewRecorder()
		c.putUrgentSettings(putW, putReq)
		if putW.Code != http.StatusOK || toolsChanged != 1 {
			t.Fatalf("toolsChanged = %d, status = %d", toolsChanged, putW.Code)
		}
	})
}
