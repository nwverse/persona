package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type directAgyFixture struct {
	t        *testing.T
	rawID    string
	sid      string
	dir      string
	agyDir   string
	brainDir string
	call     func(method string, params, out any) error
	events   chan directEvent
	done     chan error
	stop     context.CancelFunc
}

type directEvent struct {
	method string
	params json.RawMessage
}

func newDirectAgyFixture(t *testing.T, rawID string) *directAgyFixture {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "agy-tt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	t.Setenv("PERSONA_HOME", dir)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(dir, "herdr.sock"))
	agyDir := filepath.Join(dir, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", agyDir)
	brainDir := filepath.Join(agyDir, "brain", rawID)
	if err := os.MkdirAll(filepath.Join(brainDir, ".system_generated", "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	host, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	device, manager := net.Pipe()
	events := make(chan directEvent, 64)
	peer := rpc.New("fixture-manager", manager)
	peer.OnEvent = func(method string, params json.RawMessage) {
		events <- directEvent{method: method, params: append(json.RawMessage(nil), params...)}
	}
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return struct{}{}, nil
	}
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx, device, device, nil) }()
	go func() { _ = peer.Serve(ctx, manager) }()
	f := &directAgyFixture{
		t: t, rawID: rawID, sid: "agy-" + rawID, dir: dir, agyDir: agyDir, brainDir: brainDir,
		events: events, done: done, stop: cancel,
		call: func(method string, params, out any) error {
			callCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			defer stop()
			return peer.Call(callCtx, method, params, out)
		},
	}
	t.Cleanup(func() {
		cancel()
		_ = manager.Close()
		_ = device.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fixture Node did not stop")
		}
		_ = os.RemoveAll(dir)
	})
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var info struct{}
		err := f.call("node.info", struct{}{}, &info)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("node RPC did not become ready: %v", err)
		}
		<-ticker.C
	}
	return f
}

func (f *directAgyFixture) writeTranscript(lines ...string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".system_generated", "logs", "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeNotices(raw string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-prompt-notices"), []byte(raw), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeSteered(raw string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-steered-inputs"), []byte(raw), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeRetries(entries ...map[string]any) {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "retries": entries})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-prompt-retries"), raw, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func retryEntry(base, inputCount int, text string, startedAt, retriedAt, endedAt time.Time) map[string]any {
	return map[string]any{
		"base":       base,
		"inputCount": inputCount,
		"textHash":   hashForTest(text),
		"startedAt":  float64(startedAt.UnixMilli()),
		"retriedAt":  float64(retriedAt.UnixMilli()),
		"endedAt":    float64(endedAt.UnixMilli()),
	}
}

func (f *directAgyFixture) items() []proto.Item {
	f.t.Helper()
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 100}, &page); err != nil {
		f.t.Fatalf("session.items: %v", err)
	}
	return page.Items
}

func noticeReceipt(entries ...map[string]any) string {
	raw, err := json.Marshal(map[string]any{"version": 1, "notices": entries})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func noticeEntry(input int, startedAt time.Time, text, noticeText, noticeAt, turnError string) map[string]any {
	notice := map[string]any{"text": noticeText, "ts": noticeAt}
	if turnError != "" {
		notice["error"] = map[string]any{"turn_error": turnError, "turn_error_kind": "user"}
	}
	return map[string]any{
		"input": input, "startedAt": float64(startedAt.UnixMilli()),
		"textHash": hashForTest(text), "notice": notice,
	}
}

func itemIndex(items []proto.Item, pred func(proto.Item) bool) int {
	for i, item := range items {
		if pred(item) {
			return i
		}
	}
	return -1
}

func TestAgyDirectReadRetryDuplicateAndSteeredInputFollowup(t *testing.T) {
	t.Run("automatic retry duplicate is hidden and notice ordinals stay aligned", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888811")
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":""}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Recovered."}`,
			`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Next."}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Done."}`,
		)
		f.writeRetries(retryEntry(-1, 1, "Retry me.", at, at.Add(2*time.Second), at.Add(4*time.Second)))
		f.writeNotices(noticeReceipt(
			noticeEntry(1, at, "Retry me.", "API Error: First turn failed", ts(8*time.Second), "First turn failed"),
			noticeEntry(2, at.Add(4*time.Second), "Next.", "API Error: Second turn failed", ts(9*time.Second), "Second turn failed"),
		))
		items := f.items()
		var retryUsers int
		for _, item := range items {
			if item.Role == "user" && item.Text == "Retry me." {
				retryUsers++
			}
		}
		if retryUsers != 1 {
			t.Fatalf("retry duplicate was not hidden: got %d copies of the prompt in %+v", retryUsers, items)
		}
		recovered := itemIndex(items, func(it proto.Item) bool { return it.Text == "Recovered." })
		next := itemIndex(items, func(it proto.Item) bool { return it.Text == "Next." })
		done := itemIndex(items, func(it proto.Item) bool { return it.Text == "Done." })
		firstNotice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: First turn failed" })
		secondNotice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Second turn failed" })
		if recovered < 0 || next < 0 || done < 0 || firstNotice < 0 || secondNotice < 0 {
			t.Fatalf("missing projected items: %+v", items)
		}
		if !(recovered < firstNotice && firstNotice < next) {
			t.Fatalf("first notice was flushed before the retry turn finished: recovered=%d notice=%d next=%d items=%+v", recovered, firstNotice, next, items)
		}
		if items[firstNotice].Seq != 4 {
			t.Fatalf("first notice seq = %d, want tail seq 4", items[firstNotice].Seq)
		}
		if !(done < secondNotice) || items[secondNotice].Seq != 6 {
			t.Fatalf("second notice did not match input ordinal 2 at tail seq 6: done=%d notice=%d item=%+v", done, secondNotice, items[secondNotice])
		}
	})

	for _, tc := range []struct {
		name       string
		rawSteered bool
	}{
		{name: "raw steered field"},
		{name: "persisted steered marker file"},
	} {
		t.Run("steered input stays in the current turn ("+tc.name+")", func(t *testing.T) {
			f := newDirectAgyFixture(t, map[bool]string{true: "44444444-5555-4666-8777-888888888812", false: "44444444-5555-4666-8777-888888888813"}[tc.rawSteered])
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
			steeredField := ""
			if tc.rawSteered {
				steeredField = `,"steered":true`
			} else {
				f.writeSteered(`[{"ordinal":2,"text":"Steered follow-up."}]`)
			}
			f.writeTranscript(
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Owner request."}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Partial answer."}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT"`+steeredField+`,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Steered follow-up."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steered answer."}`,
				`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Next request."}`,
				`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Done."}`,
			)
			f.writeNotices(noticeReceipt(noticeEntry(1, at, "Owner request.", "API Error: Owner failed", ts(8*time.Second), "Owner failed")))
			items := f.items()
			steered := itemIndex(items, func(it proto.Item) bool { return it.Role == "user" && it.Text == "Steered follow-up." })
			answer := itemIndex(items, func(it proto.Item) bool { return it.Text == "Steered answer." })
			next := itemIndex(items, func(it proto.Item) bool { return it.Role == "user" && it.Text == "Next request." })
			notice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Owner failed" })
			if steered < 0 || answer < 0 || next < 0 || notice < 0 {
				t.Fatalf("missing projected items: %+v", items)
			}
			if !items[steered].Queued {
				t.Fatalf("steered user item was not marked queued: %+v", items[steered])
			}
			if !(steered < answer && answer < notice && notice < next) {
				t.Fatalf("notice was flushed at the steered input instead of the next non-steered boundary: steered=%d answer=%d notice=%d next=%d items=%+v", steered, answer, notice, next, items)
			}
			if items[notice].Seq != 4 {
				t.Fatalf("notice seq = %d, want turn tail seq 4", items[notice].Seq)
			}
		})
	}
}

func TestAgyDirectReadReceiptOnlyUpdateAppearsOnReload(t *testing.T) {
	f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888814")
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	f.writeTranscript(
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Check task."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Working."}`,
	)
	before := f.items()
	if itemIndex(before, func(it proto.Item) bool { return it.Kind == "notice" }) >= 0 {
		t.Fatalf("unexpected notice before receipt write: %+v", before)
	}
	f.writeNotices(noticeReceipt(noticeEntry(1, at, "Check task.", "API Error: Receipt only", ts(5*time.Second), "Receipt only")))
	after := f.items()
	notice := itemIndex(after, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Receipt only" })
	if notice < 0 {
		t.Fatalf("receipt-only update was not reflected by the direct reader: %+v", after)
	}
	if after[notice].Seq != 2 {
		t.Fatalf("notice seq = %d, want tail seq 2", after[notice].Seq)
	}
}

func TestAgyDirectReadDeliberateResendAndRetryBlockers(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("deliberate resend without retry marker is never hidden and keeps notice ordinals", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888831")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Check status."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":""}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Check status."}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"All clear."}`,
		)
		f.writeNotices(noticeReceipt(
			noticeEntry(2, at.Add(2*time.Second), "Check status.", "API Error: Second attempt notice", ts(5*time.Second), "Second attempt notice"),
		))
		items := f.items()
		var userCount int
		for _, item := range items {
			if item.Role == "user" && item.Text == "Check status." {
				userCount++
			}
		}
		if userCount != 2 {
			t.Fatalf("deliberate resend was hidden without retry marker: got %d user copies in %+v", userCount, items)
		}
		if itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Second attempt notice" }) < 0 {
			t.Fatalf("notice for ordinal 2 was lost when deliberate resend stayed visible: %+v", items)
		}

		// Writing a retry receipt afterwards invalidates the direct-read cache and hides the retry duplicate.
		f.writeRetries(retryEntry(-1, 1, "Check status.", at, at.Add(2*time.Second), at.Add(4*time.Second)))
		after := f.items()
		userCount = 0
		for _, item := range after {
			if item.Role == "user" && item.Text == "Check status." {
				userCount++
			}
		}
		if userCount != 1 {
			t.Fatalf("retry receipt update did not hide duplicate: got %d copies in %+v", userCount, after)
		}
	})

	t.Run("intervening steered input, non-401 error and out-of-window resend stop retry matching", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888832")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
			`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(time.Second)+`","content":"Retry me."}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
		)
		f.writeRetries(retryEntry(-1, 1, "Retry me.", at, at.Add(time.Second), at.Add(5*time.Second)))
		items := f.items()
		var userCount int
		for _, item := range items {
			if item.Role == "user" && item.Text == "Retry me." {
				userCount++
			}
		}
		if userCount != 3 {
			t.Fatalf("steered input did not stop retry matching: got %d copies in %+v", userCount, items)
		}

		fErr := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888833")
		fErr.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
			`{"step_index":1,"type":"ERROR_MESSAGE","source":"MODEL","status":"ERROR","created_at":"`+ts(time.Second)+`","error":"500 backend failed"}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
		)
		fErr.writeRetries(retryEntry(-1, 1, "Retry me.", at, at.Add(2*time.Second), at.Add(5*time.Second)))
		items = fErr.items()
		userCount = 0
		for _, item := range items {
			if item.Role == "user" && item.Text == "Retry me." {
				userCount++
			}
		}
		if userCount != 2 {
			t.Fatalf("intervening non-401 error did not stop retry matching: got %d copies in %+v", userCount, items)
		}

		fWindow := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888834")
		fWindow.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
			`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(10*time.Second)+`","content":"Retry me."}`,
		)
		fWindow.writeRetries(retryEntry(-1, 1, "Retry me.", at, at.Add(time.Second), at.Add(5*time.Second)))
		items = fWindow.items()
		userCount = 0
		for _, item := range items {
			if item.Role == "user" && item.Text == "Retry me." {
				userCount++
			}
		}
		if userCount != 2 {
			t.Fatalf("out-of-window resend was hidden: got %d copies in %+v", userCount, items)
		}
	})
}

func TestAgyDirectReadSteeredFollowupAfterCompactAndWakeAndTurns(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("steered prompt after /compact clears compact-turn state and reports real latest reply", func(t *testing.T) {
		f := newPaneAgyFixture(t, "44444444-5555-4666-8777-888888888835")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Earlier prompt."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Earlier reply."}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"/compact"}`,
			`{"step_index":3,"type":"CHECKPOINT","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Compacted."}`,
			`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Continue with summary."}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Real latest reply."}`,
		)
		row := f.sessionRow()
		if row.LastText != "Real latest reply." {
			t.Fatalf("LastText = %q, want %q", row.LastText, "Real latest reply.")
		}
	})

	t.Run("steered prompt preserves promptErrStep while clearing compact-turn state", func(t *testing.T) {
		f := newPaneAgyFixture(t, "44444444-5555-4666-8777-888888888836")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Owner prompt."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Partial answer."}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Steered follow-up."}`,
		)
		if err := os.WriteFile(filepath.Join(f.agyDir, "brain", f.convID, ".persona-prompt-notices"), []byte(noticeReceipt(noticeEntry(1, at, "Owner prompt.", "API Error: Owner failed", ts(8*time.Second), "Owner failed"))), 0o600); err != nil {
			t.Fatal(err)
		}
		row := f.sessionRow()
		if row.TurnError != "Owner failed" {
			t.Fatalf("TurnError = %q, want %q (promptErrStep must be preserved across steered input)", row.TurnError, "Owner failed")
		}
	})

	t.Run("steered input clears wake delivery state while keeping pending notice flush ordinary-input-only", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888837")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"First prompt."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Completed reply."}`,
			`{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Background notification"}`,
			`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steered follow-up."}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Steered reply."}`,
		)
		f.writeNotices(noticeReceipt(noticeEntry(1, at, "First prompt.", "API Error: Turn tail notice", ts(9*time.Second), "Turn tail notice")))
		items := f.items()
		for _, item := range items {
			if item.Wake {
				t.Fatalf("steered input failed to clear delivered/notified and emitted stale wake notice: %+v", items)
			}
		}
		reply := itemIndex(items, func(it proto.Item) bool { return it.Text == "Steered reply." })
		notice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Turn tail notice" })
		if reply < 0 || notice < 0 || !(reply < notice) {
			t.Fatalf("pending notice did not stay deferred past steered input: reply=%d notice=%d items=%+v", reply, notice, items)
		}
	})

	t.Run("extractAgyUsage skips steered inputs for turns and agrees with pane counter", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888838")
		subID := "eeeeeeee-5555-4666-8777-888888888838"
		subSID, _ := f.attachSubagent(subID,
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Owner prompt."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Partial."}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Steered inline."}`,
			`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steered from file."}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Finished."}`,
		)
		if err := os.WriteFile(filepath.Join(f.agyDir, "brain", subID, ".persona-steered-inputs"), []byte(`[{"ordinal":3,"text":"Steered from file."}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		var info struct {
			Turns int `json:"turns"`
		}
		if err := f.call("session.info", map[string]any{"session_id": subSID}, &info); err != nil {
			t.Fatalf("session.info: %v", err)
		}
		if info.Turns != 1 {
			t.Fatalf("session.info turns = %d, want 1 (steered inputs must not increment u.turns)", info.Turns)
		}
		pane := newPaneAgyFixture(t, "44444444-5555-4666-8777-888888888840")
		pane.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Owner prompt."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Partial."}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Steered inline."}`,
			`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steered from file."}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Finished."}`,
		)
		if err := os.WriteFile(filepath.Join(pane.agyDir, "brain", pane.convID, ".persona-steered-inputs"), []byte(`[{"ordinal":3,"text":"Steered from file."}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		row := pane.sessionRow()
		var paneInfo struct {
			Turns int `json:"turns"`
		}
		if err := pane.call("session.info", map[string]any{"session_id": row.SessionID}, &paneInfo); err != nil {
			t.Fatalf("session.info pane: %v", err)
		}
		if paneInfo.Turns != 1 {
			t.Fatalf("pane session.info turns = %d, want 1", paneInfo.Turns)
		}
	})

	t.Run("agyStepsHistory bumps projection version suffix and stale reconnect triggers reset", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888839")
		subSID, _ := f.attachSubagent("eeeeeeee-5555-4666-8777-888888888839",
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Hello."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Hi."}`,
		)
		var page struct {
			History string `json:"history"`
			ToSeq   int    `json:"to_seq"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &page); err != nil {
			t.Fatalf("session.items: %v", err)
		}
		if !strings.Contains(page.History, ":prompt-notices-v1") {
			t.Fatalf("history token %q missing bumped :prompt-notices-v1 suffix", page.History)
		}
		staleHistory := strings.Replace(page.History, ":prompt-notices-v1", "", 1)
		var watchRes struct{}
		if err := f.call("session.watch", map[string]any{"session_id": subSID, "since_seq": page.ToSeq, "history": staleHistory}, &watchRes); err != nil {
			t.Fatalf("session.watch: %v", err)
		}
		t.Cleanup(func() {
			var out struct{}
			_ = f.call("session.unwatch", map[string]any{"session_id": subSID}, &out)
		})
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-f.events:
				if ev.method != "session.items" {
					continue
				}
				var push struct {
					SessionID string `json:"session_id"`
					History   string `json:"history"`
				}
				if json.Unmarshal(ev.params, &push) == nil && push.SessionID == subSID && push.History == page.History {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for history reset after stale reconnect %q -> %q", staleHistory, page.History)
			}
		}
	})
}
