package nodeclient

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDurableReportDeadLettersPermanentRefusal(t *testing.T) {
	for _, when := range []string{"initial", "replay"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			req := Request{Name: "report_to_supervisor", CodexThreadID: "thread", Args: json.RawMessage(`{"kind":"done","text":"Complete."}`)}
			refusal, _ := json.Marshal(proto.TextResult("invalid report", true))
			calls := 0
			send := func(context.Context, any) ([]byte, error) {
				calls++
				if when == "replay" && calls <= 2 {
					res := proto.TextResult("try later", true)
					res.ErrorKind = proto.ToolErrorUnavailable
					if calls == 2 {
						res.ErrorKind = proto.ToolErrorRateLimited
					}
					return json.Marshal(res)
				}
				return refusal, nil
			}
			line, err := DurableReportCall(t.Context(), req, send)
			if err != nil || when == "initial" && string(line) != string(refusal) {
				t.Fatalf("initial call: %s, %v", line, err)
			}
			for range 3 {
				if err := ReplayReports(t.Context(), send); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if when == "replay" {
				want = 3
			}
			if calls != want {
				t.Fatalf("delivery attempted %d times, want %d", calls, want)
			}
			dir := filepath.Join(ReportQueuePath(), "dead-letter")
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("dead-letter entries = %v, err = %v", entries, err)
			}
			info, err := entries[0].Info()
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("dead-letter file is not private: %v, %v", info, err)
			}
		})
	}
}

func TestDurableReportRecoversAcrossRestart(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: "thread", Args: json.RawMessage(`{"kind":"done","text":"Investigation ready; awaiting supervisor."}`)}
	var original Request
	line, err := DurableReportCall(t.Context(), req, func(_ context.Context, r any) ([]byte, error) { original = r.(Request); return nil, ErrNoNode })
	if err != nil {
		t.Fatal(err)
	}
	var queued proto.ToolResult
	if json.Unmarshal(line, &queued) != nil || queued.IsError {
		t.Fatalf("not queued: %s", line)
	}
	entries, err := os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 1 {
		t.Fatalf("queue: %v %v", entries, err)
	}
	st, _ := os.Stat(ReportQueuePath() + "/" + entries[0].Name())
	if st.Mode().Perm() != 0600 {
		t.Fatal("report is not private")
	}
	// Transient failures leave the on-disk record intact, without an attempt limit.
	for range 6 {
		if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) { return nil, errors.New("hub unavailable") }); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	deliver := func(_ context.Context, raw any) ([]byte, error) {
		r := raw.(Request)
		calls++
		if string(r.Args) != string(original.Args) || r.CodexThreadID != "thread" || r.SessionID != "" {
			t.Fatalf("binding or receipt changed: %+v", r)
		}
		return json.Marshal(proto.TextResult("Delivered", false))
	}
	if err := ReplayReports(t.Context(), deliver); err != nil {
		t.Fatal(err)
	}
	if err := ReplayReports(t.Context(), deliver); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("replayed %d times", calls)
	}
	entries, _ = os.ReadDir(ReportQueuePath())
	if len(entries) != 0 {
		t.Fatal("acknowledged report retained")
	}
}

func TestDurableReportDoesNotQueueOtherToolsOrClaimedSessions(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	for _, req := range []Request{
		{Name: "agent_send", CodexThreadID: "thread"},
		{Name: "report_to_supervisor", SessionID: "claimed"},
		{Name: "report_to_supervisor", Assistant: true, CodexThreadID: "thread"},
	} {
		_, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return nil, ErrNoNode })
		if !errors.Is(err, ErrNoNode) {
			t.Fatal("unscoped call queued")
		}
	}
	if _, err := os.Stat(ReportQueuePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected queue: %v", err)
	}
}

func TestReportCallerLineageRejectsRecycledProcess(t *testing.T) {
	req := Request{Input: json.RawMessage(`[{"pid":2,"start":"linux:0"}]`)}
	if got := ReportCallerLineage(req); len(got) != 0 {
		t.Fatalf("recycled process accepted: %v", got)
	}
}
