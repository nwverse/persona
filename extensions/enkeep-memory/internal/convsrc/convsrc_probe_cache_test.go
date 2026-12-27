package convsrc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeConvPipeFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type fakeConvHubState struct {
	mu          sync.Mutex
	convs       []map[string]any
	msgsByID    map[string][]wire.AssistantMessage
	msgCalls    map[string]int
	lastUntil   map[string]string
	listCallCnt atomic.Int32
}

func startFakeConvHub(t *testing.T, st *fakeConvHubState) *ext.Hub {
	t.Helper()
	if st.msgCalls == nil {
		st.msgCalls = map[string]int{}
	}
	if st.lastUntil == nil {
		st.lastUntil = map[string]string{}
	}
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	hub := ext.NewHub(s2cR, c2sW)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = hub.Serve(ctx)
	}()
	go func() {
		defer s2cW.Close()
		sc := bufio.NewScanner(c2sR)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		enc := json.NewEncoder(s2cW)
		for sc.Scan() {
			var f fakeConvPipeFrame
			if json.Unmarshal(sc.Bytes(), &f) != nil || f.Method == "" {
				continue
			}
			var res any
			switch f.Method {
			case "assistant.conversations":
				st.listCallCnt.Add(1)
				res = map[string]any{"items": st.convs}
			case "assistant.messages":
				var p wire.AssistantMessagesParams
				_ = json.Unmarshal(f.Params, &p)
				st.mu.Lock()
				st.msgCalls[p.ID]++
				st.lastUntil[p.ID] = p.Until
				all := st.msgsByID[p.ID]
				st.mu.Unlock()
				var sinceT, untilT time.Time
				if p.Since != "" {
					sinceT, _ = time.Parse(time.RFC3339, p.Since)
				}
				if p.Until != "" {
					untilT, _ = time.Parse(time.RFC3339, p.Until)
				}
				var filtered []wire.AssistantMessage
				for _, m := range all {
					if !sinceT.IsZero() && m.At.Before(sinceT) {
						continue
					}
					if !untilT.IsZero() && !m.At.Before(untilT) {
						continue
					}
					filtered = append(filtered, m)
				}
				res = wire.AssistantMessagesResult{Messages: filtered}
			}
			raw, _ := json.Marshal(res)
			_ = enc.Encode(fakeConvPipeFrame{ID: f.ID, Result: raw})
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cR.Close()
		<-done
	})
	return hub
}

type noopKBSource struct{}

func (noopKBSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) { return nil, nil }
func (noopKBSource) List(context.Context, string) ([]wire.KBEntry, error)                 { return nil, nil }
func (noopKBSource) Get(context.Context, string, string) (wire.KBDetail, error)           { return wire.KBDetail{}, kbsrc.ErrNotFound }
func (noopKBSource) Day(context.Context, string, string) (wire.KBDayResult, error)        { return wire.KBDayResult{}, kbsrc.ErrNotFound }
func (noopKBSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (noopKBSource) Owner(context.Context) (wire.KBOwner, error) { return wire.KBOwner{}, nil }

func TestSpawnedConversationProbeCachesOnDailyAndReadsMultiDayWithoutObservedUntil(t *testing.T) {
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	st := &fakeConvHubState{
		convs: []map[string]any{
			{"id": "spawn-today", "title": "Supervisor Today", "updated": dayStart.Add(10 * time.Hour), "origin": "spawned"},
			{"id": "spawn-nextday", "title": "Supervisor Next Day", "updated": dayEnd.Add(2 * time.Hour), "origin": "spawned"},
		},
		msgsByID: map[string][]wire.AssistantMessage{
			"spawn-today": {
				{Seq: 1, At: dayStart.Add(9 * time.Hour), Role: "user", Content: "Please check the release checklist."},
				{Seq: 2, At: dayStart.Add(9*time.Hour + time.Minute), Role: "assistant", Content: "Checked and ready."},
			},
			"spawn-nextday": {
				{Seq: 1, At: dayStart.Add(22 * time.Hour), Role: "assistant", Content: "Automated nightly ping."},
				{Seq: 2, At: dayEnd.Add(time.Hour), Role: "user", Content: "Human reply on the next day."},
			},
		},
	}
	hub := startFakeConvHub(t, st)
	src := With(noopKBSource{}, Hub{H: hub}, time.UTC)

	var logs []string
	baseCtx := kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
		Logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})

	// Daily read sets kbsrc.WithObservedUntil(ctx, dayEnd): probe uses dayEnd, excludes next-day human turn,
	// and attaches probed turns to Conversation so Day issues 0 extra RPCs.
	dailyCtx := kbsrc.WithObservedUntil(baseCtx, dayEnd)
	entries, err := src.Recent(dailyCtx, dayStart, time.Time{})
	if err != nil {
		t.Fatalf("daily Recent failed: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != Prefix+"spawn-today" {
		t.Fatalf("expected only spawn-today admitted on single-day read, got %+v", entries)
	}
	st.mu.Lock()
	untilSent := st.lastUntil["spawn-nextday"]
	callsBeforeDay := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if untilSent != dayEnd.UTC().Format(time.RFC3339) {
		t.Fatalf("expected probe until=%s, got %q", dayEnd.UTC().Format(time.RFC3339), untilSent)
	}
	if callsBeforeDay != 1 {
		t.Fatalf("expected 1 probe message call for spawn-today, got %d", callsBeforeDay)
	}

	dayRes, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23")
	if err != nil || len(dayRes.Messages) != 2 {
		t.Fatalf("Day failed: res=%+v err=%v", dayRes, err)
	}
	st.mu.Lock()
	callsAfterDay := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if callsAfterDay != 1 {
		t.Fatalf("expected Day to reuse Conversation.probed (total 1 call), got %d", callsAfterDay)
	}

	// ClearProbeCache releases cached turns so Day reads from hub again.
	src.ClearProbeCache()
	if _, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23"); err != nil {
		t.Fatalf("Day after clear failed: %v", err)
	}
	st.mu.Lock()
	callsAfterClear := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if callsAfterClear != 2 {
		t.Fatalf("expected Day after ClearProbeCache to re-read (total 2 calls), got %d", callsAfterClear)
	}

	// Verify content-free logs contain pages, list_elapsed, and probe_elapsed.
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"pages=", "list_elapsed=", "probe_elapsed="} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected log containing %q, got:\n%s", want, joined)
		}
	}

	// Multi-day read (no ObservedUntil): next-day human turn MUST still be admitted,
	// and probed turns MUST NOT be cached on Conversation so Day reads fresh from hub.
	st.mu.Lock()
	st.msgCalls = map[string]int{}
	st.mu.Unlock()
	multiEntries, err := src.Recent(baseCtx, dayStart, dayEnd.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("multi-day Recent failed: %v", err)
	}
	if len(multiEntries) != 2 {
		t.Fatalf("expected both conversations admitted in multi-day read, got %+v", multiEntries)
	}
	if _, err := src.Day(baseCtx, Prefix+"spawn-today", "2026-12-23"); err != nil {
		t.Fatalf("Day after multi-day read failed: %v", err)
	}
	st.mu.Lock()
	multiCalls := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if multiCalls != 2 {
		t.Fatalf("multi-day read without ObservedUntil must not cache probed turns (expected 2 calls, got %d)", multiCalls)
	}
}
