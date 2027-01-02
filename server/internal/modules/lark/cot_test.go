package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// The words a turn says before a tool call go out as TEXT_MESSAGE_* narration outside any reasoning span;
// the words it ends with (its answer) are held back, and tool results carry whitelisted language metadata.
func TestCotEventsHoldTheAnswerBack(t *testing.T) {
	s := newTestService(t, newFakeHub())
	var p cotProgress
	runStart := func() botcard.CotEvent { return botcard.CotRunStarted("c1", "cot1") }
	items := []proto.Item{
		{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "我先查一下"},
		{ID: "b", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "c", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1", Text: "a.txt"},
		{ID: "d", Role: "assistant", Kind: proto.KindText, Text: "最终结论"},
	}
	ev, para := s.sink().s.cotEvents("", &p, items, "", runStart, false)
	types := []string{}
	all := ""
	for _, e := range ev {
		types = append(types, e.Type)
		all += e.Content
	}
	want := "RUN_STARTED TEXT_MESSAGE_START TEXT_MESSAGE_CONTENT TEXT_MESSAGE_END TOOL_CALL_START TOOL_CALL_END TOOL_CALL_RESULT"
	if strings.Join(types, " ") != want {
		t.Fatalf("events %v, want %s", types, want)
	}
	if para != "p-a" || p.reasoning || !strings.Contains(all, "我先查一下") || strings.Contains(all, "最终结论") || !strings.Contains(all, `"parentMessageId":"p-a"`) || !strings.Contains(all, "运行 · ls") || !strings.Contains(all, `\"language\":\"bash\"`) {
		t.Fatalf("para %q reasoning=%v, events %s", para, p.reasoning, all)
	}
	// More comes: the held words go in as TEXT_MESSAGE_* once a call follows them, and the run is not started again.
	more := []proto.Item{
		{ID: "e", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu2", ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"/x/y.go"}`)},
		{ID: "f", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu2", Text: "package main"},
	}
	ev, para = s.sink().s.cotEvents("", &p, more, para, runStart, false)
	if para != "p-d" || ev[0].Type != "TEXT_MESSAGE_START" || !strings.Contains(ev[1].Content, "最终结论") || !strings.Contains(ev[len(ev)-1].Content, `\"language\":\"go\"`) {
		t.Fatalf("second batch %v (para %q)", ev, para)
	}
	// A result whose call it did not see is left out.
	if ev, _ := s.sink().s.cotEvents("", &p, []proto.Item{{Kind: proto.KindToolResult, ToolUseID: "other"}}, para, runStart, false); len(ev) != 0 {
		t.Fatalf("stray result %v", ev)
	}
}

// cotHub is the Feishu fake with agent messages: refused when refuse is set.
func cotHub(t *testing.T, refuse bool) (*Service, *[]map[string]any, *[]string) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	var calls []string
	f.answerApp(AppFeishu, FeishuCotCreate, func(json.RawMessage) (any, error) {
		calls = append(calls, "create")
		if refuse {
			return nil, feishuAPIError(99991672)
		}
		return map[string]any{"cot_id": "cot1", "message_id": "om_cot"}, nil
	})
	f.answerApp(AppFeishu, FeishuCotAppend, func(p json.RawMessage) (any, error) {
		var m struct {
			Events []botcard.CotEvent `json:"events"`
		}
		_ = json.Unmarshal(p, &m)
		for _, e := range m.Events {
			calls = append(calls, e.Type)
		}
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuCotComplete, func(json.RawMessage) (any, error) {
		calls = append(calls, "complete")
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	s := newTestService(t, f)
	t.Cleanup(func() {
		s.chans.mu.Lock()
		var workers []*cotWorker
		for _, p := range s.chans.live {
			if p.native() != nil {
				workers = append(workers, p.native())
			}
		}
		s.chans.mu.Unlock()
		for _, w := range workers {
			w.abort()
		}
		for _, w := range workers {
			select {
			case <-w.done:
			case <-time.After(2 * time.Second):
				t.Error("native worker did not stop during cleanup")
			}
		}
	})
	return s, posts, &calls
}

func cotRun(s *Service) (*channel.Run, *chanLive) {
	r := &channel.Run{ID: "fb_m1", Channel: channel.Feishu, MachineID: "server", SessionID: "c1", ReplyTo: "om_m1", Label: "Persona", Started: time.Now()}
	prog := newLive()
	prog.items, prog.steps = []proto.Item{
		{ID: "a", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"},
		{ID: "b", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "c", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1"},
	}, []string{"运行 `ls`"}
	s.chans.mu.Lock()
	s.chans.st.Runs = append(s.chans.st.Runs, r)
	s.chans.live = map[string]*chanLive{r.ID: prog}
	s.chans.mu.Unlock()
	return r, prog
}

// cotFeatures answers the bot's status with the usual switches plus the given ids on (dm_cot, cot_answer).
func cotFeatures(s *Service, on ...string) {
	extra := map[string]bool{}
	for _, id := range on {
		extra[id] = true
	}
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, TopicCot: true, DMCot: extra["dm_cot"], CotAnswer: extra["cot_answer"]}}, nil
	})
	s.sink().s.feishuForgetStatus() // a status read moments ago would hide the switch for three seconds
}

// withCot gives r an agent message, as a run made before new turns went to the progress card has.
func withCot(s *Service, r *channel.Run) {
	s.setRunExt(r, "cot", "cot1")
	s.setRunExt(r, "cot_msg", "om_cot")
}

// After a restart mid-turn the calls already shown get their output; one whose output never came is settled at the end.
func TestCotCallsShownBeforeARestartAreSettled(t *testing.T) {
	s, _, _ := cotHub(t, false)
	r, prog := cotRun(s)
	withCot(s, r)
	prog.items = prog.items[:2] // thinking, a call without its output yet
	var events []string
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotAppend, func(p json.RawMessage) (any, error) {
		var m struct {
			Events []botcard.CotEvent `json:"events"`
		}
		_ = json.Unmarshal(p, &m)
		for _, e := range m.Events {
			events = append(events, e.Type)
		}
		return map[string]any{}, nil
	})
	s.sink().progress(context.Background(), r, time.Second, nil, "")
	if r.Ext["cot_calls"] != "tu1" {
		t.Fatalf("open calls %q", r.Ext["cot_calls"])
	}
	prog.sink.(*runLive).cot = cotProgress{} // the assistant restarted: only Ext is left
	prog.items = []proto.Item{{ID: "c", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1", Text: "a.txt"},
		{ID: "d", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu2", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"pwd"}`)}}
	events = nil
	s.finishChannelRun(r, &channel.Result{Answer: "结论"})
	if got := strings.Join(events, " "); got != "TOOL_CALL_RESULT TOOL_CALL_START TOOL_CALL_END TOOL_CALL_RESULT REASONING_END RUN_FINISHED" {
		t.Fatalf("after the restart: %s", got)
	}
}

// Words, then thinking, then a tool call: narration emits TEXT_MESSAGE_* first, then REASONING_START opens on demand
// for thinking, and thinking after the turn's last words goes in as it ends.
func TestCotThinkingWaitsForTheWordsBeforeIt(t *testing.T) {
	s := newTestService(t, newFakeHub())
	var p cotProgress
	runStart := func() botcard.CotEvent { return botcard.CotRunStarted("c1", "cot1") }
	deltas := func(ev []botcard.CotEvent) string {
		var out []string
		for _, e := range ev {
			if e.Type == "REASONING_MESSAGE_CONTENT" || e.Type == "TEXT_MESSAGE_CONTENT" {
				var m struct {
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal([]byte(e.Content), &m)
				out = append(out, e.Type+":"+m.Delta)
			}
		}
		return strings.Join(out, "|")
	}
	ev, para := s.sink().s.cotEvents("", &p, []proto.Item{
		{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "我先查一下"},
		{ID: "b", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"},
	}, "", runStart, false)
	if len(ev) != 0 {
		t.Fatalf("shown before a call follows: %s", deltas(ev))
	}
	ev, para = s.sink().s.cotEvents("", &p, []proto.Item{
		{ID: "c", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "d", Role: "assistant", Kind: proto.KindText, Text: "结论"},
		{ID: "e", Role: "assistant", Kind: proto.KindThinking, Text: "再核对"},
	}, para, runStart, false)
	if got := deltas(ev); got != "TEXT_MESSAGE_CONTENT:我先查一下|REASONING_MESSAGE_CONTENT:想一想" || para != "p-b" || !p.reasoning {
		t.Fatalf("order %q (para %q reasoning=%v)", got, para, p.reasoning)
	}
	ev, _ = s.sink().s.cotEvents("", &p, nil, para, runStart, true)
	if got := deltas(ev); got != "REASONING_MESSAGE_CONTENT:再核对" {
		t.Fatalf("at the end %q", got)
	}
}

// Thinking -> narration -> tool -> thinking closes REASONING_END before TEXT_MESSAGE_* and reopens REASONING_START on demand.
func TestCotEventsAlternatesReasoningAndNarrationOnDemand(t *testing.T) {
	s := newTestService(t, newFakeHub())
	var p cotProgress
	runStart := func() botcard.CotEvent { return botcard.CotRunStarted("c1", "cot1") }
	items := []proto.Item{
		{ID: "1", Role: "assistant", Kind: proto.KindThinking, Text: "first thought"},
		{ID: "2", Role: "assistant", Kind: proto.KindText, Text: "checking files"},
		{ID: "3", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"a.go"}`)},
		{ID: "4", Role: "assistant", Kind: proto.KindThinking, Text: "second thought"},
	}
	ev, para := s.sink().s.cotEvents("", &p, items, "", runStart, false)
	var types []string
	for _, e := range ev {
		types = append(types, e.Type)
	}
	want := strings.Join([]string{
		"RUN_STARTED",
		"REASONING_START", "REASONING_MESSAGE_START", "REASONING_MESSAGE_CONTENT", "REASONING_MESSAGE_END",
		"REASONING_END",
		"TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END",
		"TOOL_CALL_START", "TOOL_CALL_END",
		"REASONING_START", "REASONING_MESSAGE_START", "REASONING_MESSAGE_CONTENT", "REASONING_MESSAGE_END",
	}, " ")
	if got := strings.Join(types, " "); got != want || para != "p-4" || !p.reasoning {
		t.Fatalf("got  %s (para=%q reasoning=%v)\nwant %s", got, para, p.reasoning, want)
	}
}

// "COT already in terminal state" from Feishu marks cot_done=1 without flipping cot_off=1.
func TestCotAlreadyTerminalMarksDoneWithoutOff(t *testing.T) {
	t.Run("append", func(t *testing.T) {
		s, _, _ := cotHub(t, false)
		r, _ := cotRun(s)
		withCot(s, r)
		s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotAppend, func(json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot append (230001): COT already in terminal state", Data: json.RawMessage(`{"code":230001}`)}
		})
		s.sink().progress(context.Background(), r, time.Second, nil, "")
		if r.Ext["cot_done"] != "1" || r.Ext["cot_off"] != "" {
			t.Fatalf("ext = %v, want cot_done=1 and no cot_off", r.Ext)
		}
		if got := len(s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotComplete)); got != 0 {
			t.Fatalf("unexpected cot_complete calls: %d", got)
		}
	})

	t.Run("complete", func(t *testing.T) {
		s, _, _ := cotHub(t, false)
		s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotComplete, func(json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot complete (230001): COT already in terminal state", Data: json.RawMessage(`{"code":230001}`)}
		})
		if err := s.sink().cotEnd(context.Background(), "cot1", "om_cot", cotReasonDone); err != nil {
			t.Fatalf("cotEnd returned error for already-terminal state: %v", err)
		}
	})
}

type cotStubHTTPStatusError struct {
	status int
	msg    string
}

func (e cotStubHTTPStatusError) Error() string   { return e.msg }
func (e cotStubHTTPStatusError) HTTPStatus() int { return e.status }

func TestCotPushTransientPreservesQueueAndRecovers(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"rpc_230429", feishuAPIError(230429)},
		{"text_230429", errors.New("feishu cot append: 230429 operation rate limited")},
		{"text_http400_nested_230429", errors.New("feishu cot append: HTTP 400: feishu cot append: 230429 operation rate limited")},
		{"rpc_429", feishuAPIError(http.StatusTooManyRequests)},
		{"text_http429", errors.New("feishu cot append: HTTP 429")},
		{"rpc_502", feishuAPIError(http.StatusBadGateway)},
		{"text_http502", errors.New("feishu cot append: HTTP 502 bad gateway")},
		{"rpc_503", feishuAPIError(http.StatusServiceUnavailable)},
		{"text_http503", errors.New("feishu cot append: HTTP 503 service unavailable")},
		{"structured_http503", cotStubHTTPStatusError{status: http.StatusServiceUnavailable, msg: "upstream gateway unavailable"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := cotHub(t, false)
			r, prog := cotRun(s)
			withCot(s, r)
			live := &runLive{cot: cotProgress{cot: "cot1", msg: "om_cot"}}
			fail := true
			var delivered []string
			f := s.hub.(*fakeHub)
			f.answerApp(AppFeishu, FeishuCotAppend, func(p json.RawMessage) (any, error) {
				if fail {
					return nil, tc.err
				}
				var m struct {
					Events []botcard.CotEvent `json:"events"`
				}
				_ = json.Unmarshal(p, &m)
				for _, e := range m.Events {
					delivered = append(delivered, e.Type)
				}
				return map[string]any{}, nil
			})

			if !s.sink().cotPush(context.Background(), r, live, prog.items, nil) {
				t.Fatalf("cotPush returned false on transient error %v", tc.err)
			}
			if live.cot.off || r.Ext["cot_off"] != "" {
				t.Fatalf("transient error disabled CoT: off=%v ext=%v", live.cot.off, r.Ext)
			}
			if len(live.cot.queue) == 0 {
				t.Fatal("transient error cleared pending event queue")
			}
			if got := len(f.appParams(AppFeishu, FeishuCotComplete)); got != 0 {
				t.Fatalf("unexpected cot_complete calls on transient error: %d", got)
			}

			fail = false
			if !s.sink().cotPush(context.Background(), r, live, prog.items, nil) {
				t.Fatal("cotPush did not recover after transient error cleared")
			}
			if live.cot.off || r.Ext["cot_off"] != "" {
				t.Fatalf("recovered cotPush disabled CoT: off=%v ext=%v", live.cot.off, r.Ext)
			}
			if len(live.cot.queue) != 0 {
				t.Fatalf("queue still non-empty after recovery: %d", len(live.cot.queue))
			}
			if len(delivered) == 0 {
				t.Fatal("expected queued events to be delivered on recovery push")
			}
		})
	}
}

func TestCotEndRetriesTransientAndSucceeds(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"rpc_230429", feishuAPIError(230429)},
		{"text_230429", errors.New("feishu cot complete: 230429 operation rate limited")},
		{"rpc_429", feishuAPIError(http.StatusTooManyRequests)},
		{"text_http429", errors.New("feishu cot complete: HTTP 429")},
		{"rpc_502", feishuAPIError(http.StatusBadGateway)},
		{"text_http502", errors.New("feishu cot complete: HTTP 502 bad gateway")},
		{"rpc_503", feishuAPIError(http.StatusServiceUnavailable)},
		{"text_http503", errors.New("feishu cot complete: HTTP 503 service unavailable")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := cotHub(t, false)
			s.setLarkTimingList("cot_end_tries", []time.Duration{0, 0, 0})
			attempts := 0
			s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotComplete, func(json.RawMessage) (any, error) {
				attempts++
				if attempts < 3 {
					return nil, tc.err
				}
				return map[string]any{}, nil
			})
			if err := s.sink().cotEnd(context.Background(), "cot1", "om_cot", cotReasonDone); err != nil {
				t.Fatalf("cotEnd failed after transient retries: %v", err)
			}
			if attempts != 3 {
				t.Fatalf("attempts = %d, want 3", attempts)
			}
		})
	}
}

func TestCotPermanentErrorsDisablePushAndStopEndImmediately(t *testing.T) {
	now := time.Unix(100, 0)
	qp := botcodec.NewQuotaPause(func() time.Time { return now })
	qp.RecordRefusal()
	_, quotaPausedErr := qp.Allow()

	cases := []struct {
		name    string
		err     error
		refused bool
	}{
		{"rpc_99991672", feishuAPIError(99991672), true},
		{"rpc_99991679", feishuAPIError(99991679), true},
		{"rpc_99991403", feishuAPIError(botcodec.CodeMonthlyQuotaExceeded), false},
		{"rpc_230002", feishuAPIError(230002), false},
		{"rpc_230001", feishuAPIError(230001), false},
		{"text_http429_99991403", errors.New("feishu cot append: HTTP 429: feishu cot append: 99991403 monthly quota exceeded"), false},
		{"text_http500_99991403", errors.New("feishu cot append: HTTP 500: feishu cot append: 99991403 monthly quota exceeded"), false},
		{"text_http429_99991672", errors.New("feishu cot append: HTTP 429: feishu cot append: 99991672 missing permission"), true},
		{"text_http500_99991672", errors.New("feishu cot append: HTTP 500: feishu cot append: 99991672 missing permission"), true},
		{"rpc_http500_99991403", &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot append: HTTP 500", Data: json.RawMessage(`{"code":99991403}`)}, false},
		{"rpc_http429_99991672", &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot append: HTTP 429", Data: json.RawMessage(`{"code":99991672}`)}, true},
		{"rpc_http500_230002", &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot append: HTTP 500", Data: json.RawMessage(`{"code":230002}`)}, false},
		{"rpc_http503_230001", &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: "feishu cot append: HTTP 503", Data: json.RawMessage(`{"code":230001}`)}, false},
		{"quota_paused_direct", quotaPausedErr, false},
		{"quota_paused_rpc_transport_wrap", &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: quotaPausedErr.Error(), Data: json.RawMessage(`{"code":-1}`)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if cotPassing(tc.err) {
				t.Fatalf("cotPassing(%v) = true, want false", tc.err)
			}
			if got := cotRefused(tc.err); got != tc.refused {
				t.Fatalf("cotRefused(%v) = %v, want %v", tc.err, got, tc.refused)
			}

			s, _, _ := cotHub(t, false)
			s.setLarkTimingList("cot_end_tries", []time.Duration{0, 0, 0})
			r, prog := cotRun(s)
			withCot(s, r)
			live := &runLive{cot: cotProgress{cot: "cot1", msg: "om_cot"}}
			f := s.hub.(*fakeHub)
			f.answerApp(AppFeishu, FeishuCotAppend, func(json.RawMessage) (any, error) {
				return nil, tc.err
			})

			if s.sink().cotPush(context.Background(), r, live, prog.items, nil) {
				t.Fatalf("cotPush returned true on permanent error %v", tc.err)
			}
			if !live.cot.off || r.Ext["cot_off"] != "1" {
				t.Fatalf("permanent error did not disable CoT: off=%v ext=%v", live.cot.off, r.Ext)
			}
			if len(live.cot.queue) != 0 {
				t.Fatalf("permanent error left %d queued events", len(live.cot.queue))
			}
			completes := f.appParams(AppFeishu, FeishuCotComplete)
			if len(completes) != 1 || completes[0]["reason"] != cotReasonError {
				t.Fatalf("cot_complete calls = %v, want single reason=%q", completes, cotReasonError)
			}

			endAttempts := 0
			f.answerApp(AppFeishu, FeishuCotComplete, func(json.RawMessage) (any, error) {
				endAttempts++
				return nil, tc.err
			})
			if err := s.sink().cotEnd(context.Background(), "cot1", "om_cot", cotReasonDone); err == nil {
				t.Fatalf("cotEnd succeeded unexpectedly for permanent error %v", tc.err)
			}
			if endAttempts != 1 {
				t.Fatalf("cotEnd attempts = %d, want 1 (must not retry permanent errors)", endAttempts)
			}
		})
	}
}

func TestCotPassingClassificationProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rpcCode := rapid.SampledFrom([]int{
			0,
			99991672, 99991679,
			botcodec.CodeMonthlyQuotaExceeded,
			230001, 230002, 230006, 230013, 230099,
			230020, 230429, 99991400, 99991500,
			99991661, 99991662, 99991663,
		}).Draw(rt, "rpcCode")
		httpStatus := rapid.SampledFrom([]int{0, 200, 400, 403, 429, 500, 502, 503}).Draw(rt, "httpStatus")
		format := rapid.SampledFrom([]string{"rpc", "canonical", "api_or_status"}).Draw(rt, "format")

		var err error
		switch {
		case rpcCode > 0:
			switch format {
			case "rpc":
				msg := fmt.Sprintf("feishu cot append: %d failure", rpcCode)
				if httpStatus > 0 {
					msg = fmt.Sprintf("feishu cot append: HTTP %d: %s", httpStatus, msg)
				}
				data, _ := json.Marshal(map[string]int{"code": rpcCode})
				err = &rpc.Error{Code: assistantwire.CodeFeishuAPI, Message: msg, Data: data}
			case "canonical":
				if httpStatus > 0 {
					err = fmt.Errorf("feishu cot append: HTTP %d: feishu cot append: %d failure", httpStatus, rpcCode)
				} else {
					err = fmt.Errorf("feishu cot append: %d failure", rpcCode)
				}
			default:
				msg := "failure"
				if httpStatus > 0 {
					msg = fmt.Sprintf("HTTP %d failure", httpStatus)
				}
				err = &botcard.APIError{Op: "cot append", Code: rpcCode, Msg: msg}
			}
		case httpStatus > 0:
			switch format {
			case "rpc":
				err = fmt.Errorf("feishu cot append: HTTP %d", httpStatus)
			case "canonical":
				err = fmt.Errorf("feishu cot complete: HTTP %d upstream error", httpStatus)
			default:
				err = cotStubHTTPStatusError{status: httpStatus, msg: "gateway status error"}
			}
		default:
			err = errors.New("feishu cot append: uncoded failure")
		}

		passing := cotPassing(err)
		refused := cotRefused(err)
		if passing && refused {
			rt.Fatalf("cotPassing and cotRefused must be mutually exclusive for %v", err)
		}

		switch rpcCode {
		case 99991672, 99991679:
			if !refused || passing {
				rt.Fatalf("scope refusal %d (http=%d fmt=%s): refused=%v passing=%v, want true/false", rpcCode, httpStatus, format, refused, passing)
			}
		case botcodec.CodeMonthlyQuotaExceeded:
			if passing {
				rt.Fatalf("monthly quota %d (http=%d fmt=%s): passing=true, want false", rpcCode, httpStatus, format)
			}
		case 230001, 230002, 230006, 230013, 230099:
			if passing {
				rt.Fatalf("permanent code %d (http=%d fmt=%s): passing=true, want false", rpcCode, httpStatus, format)
			}
		case 230020, 230429, 99991400, 99991500, 99991661, 99991662, 99991663:
			if !passing {
				rt.Fatalf("transient code %d (http=%d fmt=%s): passing=false, want true", rpcCode, httpStatus, format)
			}
		case 0:
			wantTransientHTTP := httpStatus == 429 || (httpStatus >= 500 && httpStatus < 600)
			if passing != wantTransientHTTP {
				rt.Fatalf("bare http=%d (fmt=%s): passing=%v, want %v", httpStatus, format, passing, wantTransientHTTP)
			}
		}
	})
}
