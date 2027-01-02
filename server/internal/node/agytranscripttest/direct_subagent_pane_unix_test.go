//go:build unix

package agytranscripttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestHerdrPaneDirectForegroundSubagentBinding verifies that when a terminal pane directly opens
// an Antigravity built-in subagent conversation (holding its kernel presence/<id>.lock FLOCK, e.g.
// via `agy --conversation <subagent-id>` or host auto-resume), Persona binds the pane to that
// subagent conversation instead of redirecting back to its parent, merges the companion row without
// misclassifying the pane as an orphan Orca worker, serves the subagent's live transcript, and
// keeps normal background subagents (without a presence flock) redirecting to their parent.
func TestHerdrPaneDirectForegroundSubagentBinding(t *testing.T) {
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir := home.dir
	agyDir := filepath.Join(dir, ".gemini", "antigravity-cli")

	const (
		parentID    = "11111111-2222-4333-8444-555555555581"
		subID       = "22222222-3333-4444-8555-666666666682"
		bgSubID     = "33333333-4444-4555-8666-777777777783"
		parentRowID = "agy-" + parentID
		subRowID    = "agy-" + subID
		directPane  = "w1:p1"
		bgPane      = "w1:p2"
	)

	writeTranscript := func(id, body string) {
		p := filepath.Join(agyDir, "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeTranscript(parentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-26T10:00:00Z","content":"Parent task"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-26T10:00:01Z","content":"Parent stopped.","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"worker"}}]}`+"\n")
	writeTranscript(subID, fmt.Sprintf(
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","created_at":"2026-12-26T10:01:00Z","content":"[Message] sender=%s"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-26T10:02:00Z","content":"Direct subagent live reply."}`+"\n", parentID))
	writeTranscript(bgSubID, fmt.Sprintf(
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","created_at":"2026-12-26T10:03:00Z","content":"[Message] sender=%s"}`+"\n", parentID))

	// Hold a real kernel FLOCK on presence/<subID>.lock from this test process; bgSubID has no lock.
	holdAgyPresenceLock(t, agyDir, subID)

	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	agents := []any{
		map[string]any{
			"agent":                   "agy",
			"agent_status":            proto.StatusWorking,
			"pane_id":                 directPane,
			"tab_id":                  "w1:t1",
			"workspace_id":            "w1",
			"cwd":                     dir,
			"terminal_title_stripped": "agy",
			"terminal_title":          "agy",
			"agent_session": map[string]any{
				"kind":   "id",
				"value":  subID,
				"source": "herdr:antigravity_cli",
				"agent":  "agy",
			},
		},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     any            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				var result any = map[string]any{}
				switch req.Method {
				case "session.snapshot":
					mu.Lock()
					cur := append([]any(nil), agents...)
					mu.Unlock()
					result = map[string]any{
						"snapshot": map[string]any{
							"workspaces": []any{},
							"tabs":       []any{},
							"panes":      []any{},
							"agents":     cur,
						},
					}
				case "pane.process_info":
					pane, _ := req.Params["pane_id"].(string)
					if pane == directPane {
						result = map[string]any{
							"process_info": map[string]any{
								"foreground_processes": []any{map[string]any{"pid": os.Getpid(), "name": "agy", "argv0": "agy"}},
							},
						}
					} else {
						result = map[string]any{
							"process_info": map[string]any{
								"foreground_processes": []any{},
							},
						}
					}
				}
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "attach.sock"),
		HookPath:    filepath.Join(dir, "node.sock"),
		RuntimePath: filepath.Join(dir, "runtime.sock"),
	}
	f := startNodeRPC(t, nodeRPCOptions{
		peerName:    "direct-subagent-pane-manager",
		callTimeout: 15 * time.Second,
		serve: func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		},
	})

	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) string { return at.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }
	dialFakeRuntime(t, cfg.RuntimePath, "fake-agy",
		map[string]any{
			"runtime":  "agy",
			"agent":    "agy",
			"data_dir": agyDir,
			"caps":     map[string]any{"send": true},
		},
		[]any{
			map[string]any{
				"session_id": parentRowID,
				"agent":      "agy",
				"cwd":        dir,
				"status":     "done",
				"title":      "Parent task",
				"last_text":  "Parent stopped.",
				"updated_at": ts(1),
			},
			map[string]any{
				"session_id":        subRowID,
				"agent":             "agy",
				"cwd":               dir,
				"status":            "working",
				"title":             "Subagent worker",
				"last_text":         "Direct subagent live reply.",
				"is_subagent":       true,
				"parent_session_id": parentRowID,
				"root_session_id":   parentRowID,
				"updated_at":        ts(2),
			},
		},
		nil,
	)

	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := f.call("sessions.list", struct{}{}, &out); err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	rows := make(map[string]proto.Session, len(out.Sessions))
	for _, s := range out.Sessions {
		rows[s.SessionID] = s
	}

	paneRow, ok := rows["agy-w1-p1"]
	if !ok {
		t.Fatalf("missing pane row agy-w1-p1 in %+v", out.Sessions)
	}
	if paneRow.IsSubagent {
		t.Fatalf("direct foreground subagent pane must not be marked IsSubagent (orphan Orca worker): %+v", paneRow)
	}
	if !slices.Contains(paneRow.Aliases(), subRowID) {
		t.Fatalf("pane row aliases = %v, want to contain %q", paneRow.Aliases(), subRowID)
	}
	if paneRow.LastText != "Direct subagent live reply." {
		t.Fatalf("pane row last_text = %q, want subagent live reply", paneRow.LastText)
	}
	if _, dup := rows[subRowID]; dup {
		t.Fatalf("companion row %q was not absorbed by live pane agy-w1-p1", subRowID)
	}
	if _, ok := rows[parentRowID]; !ok {
		t.Fatalf("parent companion row %q should remain listed independently", parentRowID)
	}

	// Verify session.items serves subID's live transcript rather than dead parentID's transcript.
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := f.call("session.items", map[string]any{"session_id": "agy-w1-p1"}, &page); err != nil {
		t.Fatalf("session.items: %v", err)
	}
	foundSubReply := false
	for _, it := range page.Items {
		if it.Text == "Direct subagent live reply." {
			foundSubReply = true
		}
		if it.Text == "Parent stopped." {
			t.Fatalf("session.items served stale parent transcript instead of direct foreground subagent: %+v", page.Items)
		}
	}
	if !foundSubReply {
		t.Fatalf("session.items missing subagent live reply: %+v", page.Items)
	}

	// Verify a second pane reporting a normal background subagent (no presence flock) still resolves to parentID.
	mu.Lock()
	agents = append(agents, map[string]any{
		"agent":                   "agy",
		"agent_status":            proto.StatusWorking,
		"pane_id":                 bgPane,
		"tab_id":                  "w1:t2",
		"workspace_id":            "w1",
		"cwd":                     dir,
		"terminal_title_stripped": "agy",
		"terminal_title":          "agy",
		"agent_session": map[string]any{
			"kind":   "id",
			"value":  bgSubID,
			"source": "herdr:antigravity_cli",
			"agent":  "agy",
		},
	})
	mu.Unlock()

	if err := f.call("sessions.list", struct{}{}, &out); err != nil {
		t.Fatalf("sessions.list (with bg pane): %v", err)
	}
	rows = make(map[string]proto.Session, len(out.Sessions))
	for _, s := range out.Sessions {
		rows[s.SessionID] = s
	}
	bgRow, ok := rows["agy-w1-p2"]
	if !ok {
		t.Fatalf("missing bg pane row agy-w1-p2 in %+v", out.Sessions)
	}
	if !slices.Contains(bgRow.Aliases(), parentRowID) {
		t.Fatalf("background subagent pane aliases = %v, want parent %q", bgRow.Aliases(), parentRowID)
	}
}
