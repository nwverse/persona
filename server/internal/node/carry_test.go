package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// carryTranscript is a transcript of about 8 KiB (twice bgHeadLen) whose background command started at; tag makes its
// first line differ from another one's of the same length.
func carryTranscript(at time.Time, tag byte) []byte {
	ts := at.UTC().Format(time.RFC3339)
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"type":"user","uuid":"u0","timestamp":%q,"cwd":"/work/carry","message":{"role":"user","content":"start %c"}}`+"\n", ts, tag)
	fmt.Fprintf(&b, `{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 600","run_in_background":true}}]}}`+"\n", ts)
	fmt.Fprintf(&b, `{"type":"user","uuid":"u1","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command running in background with ID: b1. Output is being written to: /tmp/tasks/b1.output"}]}}`+"\n", ts)
	for i := 0; b.Len() < 2*metadata.HeadLen; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"p%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"waiting %d"}]}}`+"\n", i, ts, i)
	}
	return b.Bytes()
}

// A scan carried to the next connection's Node resumes only while the path holds the same file and head bytes.
func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Carried quick metas are reused on reconnect when size+mtime match, and zeroed readAt forces a re-read on change.
func TestAttachCarriesBackgroundScans(t *testing.T) {
	home := shortHome(t)
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_CONFIG_DIR", "HERDR_CONFIG_PATH", "XDG_CONFIG_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PATH", os.Getenv("PATH"))
	defer func(v int64) { metadata.SyncLimit = v }(metadata.SyncLimit)
	metadata.SyncLimit = 1 << 10
	const id = "c0ffee00-0000-4000-8000-000000000001"
	path := filepath.Join(home, ".claude", "projects", "-work-carry", id+".jsonl")
	writeFile(t, path, string(carryTranscript(time.Now(), 'a')))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var nodes []*Node
	extra, done := make(chan net.Conn), make(chan error, 1)
	go func() {
		done <- attachTestResident(ctx, func() (*Node, error) {
			n, err := New("test")
			if err == nil {
				testSetScan(n, func() map[int]claude.ProcEnv { return nil })
				setProcesses(n, func() []codexdiscovery.Process { return nil })
				setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) { return nil, true })
				mu.Lock()
				nodes = append(nodes, n)
				mu.Unlock()
			}
			return n, err
		}, extra, nil)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Attach: %v", err)
		}
	}()
	connect := func() (*rpc.Peer, net.Conn) {
		a, b := net.Pipe()
		hub := rpc.New("h", a)
		hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		go func() { _ = hub.Serve(ctx, a) }()
		extra <- b
		if err := hub.Call(ctx, "node.configure", map[string]any{"machine_id": "m1", "herdr_autostart": false, "botmux": false}, nil); err != nil {
			t.Fatal(err)
		}
		return hub, a
	}
	nodeOf := func(i int) *Node {
		mu.Lock()
		defer mu.Unlock()
		return nodes[i]
	}
	listed := func(hub *rpc.Peer, i int, readMeta bool) bool {
		t.Helper()
		sessionlist.CachedScan().Lock()
		sessionlist.CachedScan().Restamp(time.Time{})
		sessionlist.CachedScan().Unlock()
		if i == 1 {
			(claudeCLI{plainCLI{nodeOf(0)}}).Offline().AppendOffline(nil, nil)
		}
		var reply struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := hub.Call(ctx, "sessions.list", map[string]any{}, &reply); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(reply.Sessions, func(s proto.Session) bool { return s.SessionID == id }) {
			t.Fatalf("%s is not listed", id)
		}
		n := nodeOf(i)
		m := n.transcriptMetaCache.Metas().Value(path)
		if readMeta {
			m = n.metadata().Read(path, mustStat(t, path))
		}
		return !m.Pending() && len(m.Background()) == 1 && strings.Contains(m.Background()[0].Command, "sleep 600")
	}
	scanOf := func(i int) *metadata.Scan { return nodeOf(i).transcriptMetaCache.Scans().Value(path) }
	hub, conn := connect()
	if listed(hub, 0, false) {
		t.Fatal("first connection: the first list has the task before any read of the transcript")
	}
	waitFor(t, "the first connection's read of the transcript", func() bool { return listed(hub, 0, true) })
	first := scanOf(0)
	conn.Close()
	hub, conn = connect()
	defer conn.Close()
	if !listed(hub, 1, true) || scanOf(1) != first {
		t.Fatal("second connection: missing carried background task or scan")
	}
}

// Concurrent reconnects handing carry maps across one resident bundle must stay race-free.
func TestCarryConcurrentReconnects(t *testing.T) {
	c := &connectionCarry{bg: &transcriptindex.Carry[metadata.Meta, *metadata.Scan]{}, finished: &finishedCarry{}}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				old := &Node{blockedAt: map[string]time.Time{"b": time.Now()}}
				old.terminals.Remember("p", "server", "s")
				old.terminals.MarkWorktree("t")
				old.transcriptMetaCache.Metas().Put("s.jsonl", metadata.FromTail(transcripttail.QuickMeta{Size: 42}).WithReadAt(time.Now()))
				c.handOver(old)
				next := &Node{state: newRecords()}
				c.adopt(next)
			}
		}()
	}
	wg.Wait()
}
