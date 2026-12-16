package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestJobsStatus(t *testing.T) {
	ctx := t.Context()
	s, err := jobStatus(ctx, "one", func(_ context.Context, m string, in, out any) error {
		if m != "jobs.status" || in.(w.JobsStatusParams).JobKey != "one" {
			t.Fatal(m, in)
		}
		return json.Unmarshal([]byte(`{"jobs":[{"job_key":"other"},{"job_key":"one","state":"running","done":2,"total":4,"cursor":"two","progress_at":"2026-01-01T00:00:00Z","extra":1}]}`), out)
	})
	if err != nil || s.Cursor != "two" || *s.Processed != 2 || *s.Total != 4 || s.ProgressAt == nil {
		t.Fatal(s, err)
	}
	g := jobGate{busy: make(chan struct{}, 1)}
	_, err = g.run(ctx, func(context.Context) (w.JobSnapshot, error) {
		return w.JobSnapshot{}, &rpc.Error{Code: wire.ErrorCodeUnknownMethod}
	})
	if !errors.Is(err, errJobUnsupported) {
		t.Fatal(err)
	}
	s, err = (&Manager{}).ProbeJob(ctx, "off", w.ProbeSpec{})
	if err != nil || s.State != w.StateUnavailable {
		t.Fatal(s, err)
	}
}
func TestJobsStatusIsolation(t *testing.T) {
	g := jobGate{busy: make(chan struct{}, 1)}
	var active atomic.Int32
	var wg sync.WaitGroup
	started := make(chan struct{}, 6)
	release := make(chan struct{})
	for range 6 {
		wg.Go(func() {
			started <- struct{}{}
			_, err := g.run(t.Context(), func(ctx context.Context) (w.JobSnapshot, error) {
				d, ok := ctx.Deadline()
				if !ok || time.Until(d) > 8*time.Second || time.Until(d) < 7*time.Second || active.Add(1) != 1 {
					t.Error("deadline or overlap")
				}
				<-release
				active.Add(-1)
				return w.JobSnapshot{}, nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	for range 6 {
		<-started
	}
	close(release)
	wg.Wait()
	calls := 0
	for range 4 {
		g.run(t.Context(), func(context.Context) (w.JobSnapshot, error) {
			calls++
			return w.JobSnapshot{}, context.DeadlineExceeded
		})
	}
	if calls != 3 || time.Until(g.until) < 599*time.Second {
		t.Fatal(calls, g.until)
	}
}
func TestJobsChanged(t *testing.T) {
	h := &Manager{}
	for _, v := range []string{"", `{}`, `{"job_key":3}`, `{"state":"failed"}`} {
		h.jobProbes.changed("demo", []byte(v))
	}
	for range 1000 {
		h.jobProbes.changed("demo", []byte(`{"job_key":"one","extension_id":"other","state":"failed"}`))
	}
	if len(h.JobHints()) != 1 {
		t.Fatal(len(h.JobHints()))
	}
	if hint := <-h.JobHints(); hint.ExtensionID != "demo" || hint.JobKey != "one" {
		t.Fatal(hint)
	}
}
func TestJobsStatusTool(t *testing.T) {
	var tool offeredTool
	tool.item.ID = "sync_status"
	tool.item.InputSchema = []byte(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":false}`)
	spec := w.ProbeSpec{JobKey: "one", Tool: "sync_status", Args: []byte(`{"id":1}`)}
	calls := 0
	call := func(ctx context.Context, m string, in, out any) error {
		calls++
		main, guest, ok := connector.ToolCallScopeOf(ctx)
		if !main || guest || !ok || m != extwire.MCPToolsCallMethod || in.(wire.MCPToolCallParams).ReviewTicket != "" {
			t.Fatal("unsafe dispatch")
		}
		out.(*wire.MCPToolCallResult).Text = `{"state":"paused","extra":true}`
		return nil
	}
	for _, access := range []string{"", "write", "other"} {
		tool.item.Access = access
		if _, err := statusTool(t.Context(), tool, spec, call); err == nil {
			t.Fatal(access)
		}
	}
	tool.item.Access = wire.MCPToolAccessRead
	for _, a := range []string{"{}", "null", `{"id":"1"}`, `{"id":1,"extra":true}`, strings.Repeat(" ", 2048) + `{"id":1}`} {
		bad := spec
		bad.Args = []byte(a)
		if _, err := statusTool(t.Context(), tool, bad, call); err == nil {
			t.Fatal(a)
		}
	}
	s, err := statusTool(t.Context(), tool, spec, call)
	if err != nil || s.State != w.StatePaused || calls != 1 {
		t.Fatal(s, err, calls)
	}
}
