package nodeclient

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReportQueuePath is the node-local transport spool, not authoritative task state.
func ReportQueuePath() string { return filepath.Join(identity.HomeDir(), "report-outbox") }

// DurableReportCall keeps a worker report until the node has acknowledged delivery. Other tools never enter this spool.
// Only stable pane/thread bindings can be replayed: raw claimed session IDs are not credentials.
func DurableReportCall(ctx context.Context, req any, send Dialer) ([]byte, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var r Request
	if json.Unmarshal(raw, &r) != nil || r.Name != "report_to_supervisor" || r.Assistant || r.Guest || (r.Pane == "" && r.CodexThreadID == "") {
		return send(ctx, req)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(r.Args, &args) != nil || args == nil {
		return send(ctx, req)
	}
	id := NewAttempt()
	args["report_id"], _ = json.Marshal(id)
	at := time.Now().UTC()
	args["reported_at"], _ = json.Marshal(at)
	r.Args, _ = json.Marshal(args)
	// Replay resolves this binding again through the node's own session registry and the manager's task scope.
	r.Kind, r.SessionID, r.LaunchKey = "cli.call", "", ""
	r.Input, _ = json.Marshal(reportCallerSnapshot())
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	raw, _ = json.Marshal(r)
	tmp, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	path := filepath.Join(dir, id+".json")
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	line, err := send(ctx, r)
	if reportAcknowledged(line, err) {
		_ = os.Remove(path)
		return line, err
	}
	// Keep refused records too: return the refusal to the caller, and leave recovery evidence for the next scoped retry.
	var res proto.ToolResult
	if err == nil && json.Unmarshal(line, &res) == nil && res.IsError && res.ErrorKind != proto.ToolErrorUnavailable {
		return line, nil
	}
	queued, _ := json.Marshal(proto.TextResult("Report saved in the local delivery queue; it has not reached the supervisor yet. The node will retry after reconnecting.", false))
	return queued, nil
}

func reportAcknowledged(line []byte, err error) bool {
	var res proto.ToolResult
	return err == nil && json.Unmarshal(line, &res) == nil && !res.IsError && len(res.Content) > 0
}

// ReplayReports retries persisted reports without an expiry or retry-count cutoff. Callers provide scoped delivery.
func ReplayReports(ctx context.Context, send Dialer) error {
	entries, err := os.ReadDir(ReportQueuePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(ReportQueuePath(), entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var req Request
		if json.Unmarshal(raw, &req) != nil || req.Name != "report_to_supervisor" || req.Assistant || req.Guest || req.Kind != "cli.call" {
			continue
		}
		line, err := send(ctx, req)
		if reportAcknowledged(line, err) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// reportCallerProcess is a private transport snapshot, never a caller-supplied session credential.
type reportCallerProcess struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

func reportCallerSnapshot() []reportCallerProcess {
	var out []reportCallerProcess
	for pid, depth := os.Getpid(), 0; pid > 1 && depth < 64; depth++ {
		if start := procinfo.StartMark(pid); start != "" {
			out = append(out, reportCallerProcess{PID: pid, Start: start})
		}
		next, err := procinfo.Parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// ReportCallerLineage returns only original processes that still have the same OS start identity.
// Missing provenance or recycled PIDs must not turn a rejected Assistant call into an Agent call on replay.
func ReportCallerLineage(req Request) []int {
	var frames []reportCallerProcess
	if json.Unmarshal(req.Input, &frames) != nil || len(frames) > 64 {
		return nil
	}
	var out []int
	for _, frame := range frames {
		if frame.PID > 1 && frame.Start != "" && procinfo.StartMark(frame.PID) == frame.Start {
			out = append(out, frame.PID)
		}
	}
	return out
}
