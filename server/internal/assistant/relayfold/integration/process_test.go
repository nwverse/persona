//go:build unix

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	personadEnv = "DRILL_PERSONAD" // the real program, built by the runner
	nodeDirEnv  = "DRILL_NODE_DIR"
)

// playNode is this test binary run as ssh by a real manager: the computer, whose state is the files of dir, so that it
// outlives the manager. A real node's process does too; here only what it remembers matters. It returns the exit code.
func playNode(dir string, args []string) int {
	command := strings.Join(args, " ")
	if !strings.HasSuffix(command, "node --stdio") {
		if strings.HasSuffix(command, " true") {
			return 0
		}
		return 1
	}
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	p := rpc.New("n", os.Stdout)
	p.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			OnceID    string `json:"once_id"`
		}
		_ = json.Unmarshal(raw, &in)
		at := time.Now().UTC()
		var rows []proto.Session
		for _, id := range []string{"conv_main", "side"} {
			rows = append(rows, proto.Session{SessionID: id, Title: id, Assistant: true, Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: at.Add(-time.Hour)})
		}
		switch method {
		case "node.info":
			return proto.NodeInfo{Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion, ModelConfiguration: true,
				Capabilities: append([]string{nodeproto.MachineUID}, nodeproto.Required...), Hostname: "drill", OS: "linux", Arch: "amd64",
				Home: "/home/drill", Version: "dev", Program: nodeproto.ProgramPersonad, MachineUID: "relay-crash-drill"}, nil
		case "sessions.list":
			return map[string]any{"sessions": rows}, nil
		case "session.items":
			if exists("unreadable") {
				return nil, &rpc.Error{Code: "internal", Message: "the transcript is not loaded yet"}
			}
			items := []proto.Item{}
			for _, it := range readTook(dir) {
				if it.Session == in.SessionID {
					items = append(items, it.Item)
				}
			}
			return map[string]any{"items": items}, nil
		case "assistant.send", "session.send":
			receipt := "receipt-" + in.OnceID
			if in.OnceID != "" && exists(receipt) {
				return map[string]any{"ok": true, "session_id": in.SessionID}, nil
			}
			_ = os.WriteFile(filepath.Join(dir, receipt), nil, 0o600)
			line, _ := json.Marshal(tookLine{in.SessionID, proto.Item{Seq: len(readTook(dir)) + 1, Role: "user", Kind: proto.KindText, Text: in.Text, TS: at}})
			f, err := os.OpenFile(filepath.Join(dir, "took"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
			if exists("hold") { // the driver stops the process that asked, by its id, before it hears
				_ = os.WriteFile(filepath.Join(dir, "asked-by.tmp"), []byte(strconv.Itoa(os.Getppid())), 0o600)
				_ = os.Rename(filepath.Join(dir, "asked-by.tmp"), filepath.Join(dir, "asked-by"))
				select {}
			}
			return map[string]any{"ok": true, "session_id": in.SessionID}, nil
		}
		return map[string]any{}, nil
	}
	_ = p.Serve(context.Background(), os.Stdin)
	return 0
}

// tookLine is a message a conversation was given.
type tookLine struct {
	Session string
	Item    proto.Item
}

func readTook(dir string) (items []tookLine) {
	raw, _ := os.ReadFile(filepath.Join(dir, "took"))
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var it tookLine
		if len(line) > 0 && json.Unmarshal(line, &it) == nil {
			items = append(items, it)
		}
	}
	return items
}

// TestRealProcessKilled runs the real program: a hub that starts its own manager, killed with SIGKILL while the
// computer holds back the answer to a message it took. The hub starts the next manager by itself.
func TestRealProcessKilled(t *testing.T) {
	program := os.Getenv(personadEnv)
	if program == "" {
		t.Skip(personadEnv + " not set: run scripts/test/relay_crash_drill.py")
	}
	for _, tc := range []struct {
		name, class        string
		approval           bool
		reboot, unreadable bool
	}{
		{name: "approval result sent at once, node up", class: once, approval: true},
		{name: "approval result sent at once, node restarted", class: once, approval: true, reboot: true},
		{name: "message from another conversation, node up", class: atLeastOnce},
		{name: "message from another conversation, node restarted", class: atLeastOnce, reboot: true},
		{name: "message from another conversation, node restarted, transcript unreadable", class: atLeastOnce, reboot: true, unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, err := os.MkdirTemp("", "real-") // short: it holds unix sockets
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(work) })
			home, bin, dir := filepath.Join(work, "home"), filepath.Join(work, "bin"), filepath.Join(work, "node")
			state := filepath.Join(home, ".persona")
			for _, d := range []string{state, bin, dir, filepath.Join(work, "tmp")} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			self, _ := os.Executable()
			for name, to := range map[string]string{"personad": program, "ssh": self} {
				if err := os.Symlink(to, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			hubDSN, manager := seedReal(t, state, tc.approval)

			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := l.Addr().String()
			_ = l.Close()
			config, _ := json.Marshal(map[string]any{"listen": addr, "public_url": "http://" + addr, "token": "drill-" + strconv.Itoa(os.Getpid()),
				"database_url": hubDSN, "auto_update_nodes": false, "update": map[string]any{"url": "off"}, "node_packages": map[string]any{"url": "off"},
				"mesh": map[string]any{"discovery": false}, "machines": []map[string]any{{"id": "server", "name": "Drill", "kind": "ssh", "ssh_host": "server",
					"botmux": false, "herdr_autostart": false, "usage_windows": false, "codex_discovery": false}}})
			if err := os.WriteFile(filepath.Join(state, "hub.json"), config, 0o600); err != nil {
				t.Fatal(err)
			}
			touch := func(name string) {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			touch("hold")
			if tc.unreadable {
				touch("unreadable")
			}
			log, _ := os.Create(filepath.Join(work, "hub.log"))
			hub := exec.Command(filepath.Join(bin, "personad"), "hub")
			hub.Dir, hub.Stdout, hub.Stderr = work, log, log
			hub.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			hub.Env = []string{"HOME=" + home, "PERSONA_HOME=" + state, "TMPDIR=" + filepath.Join(work, "tmp"), "PATH=" + bin + ":/usr/bin:/bin", "LANG=en_US.UTF-8",
				"PERSONA_HUB_EDGE=0", "PERSONA_SPLIT_PROGRAMS=0", "PERSONA_LOCAL_NODE=0", "GOMAXPROCS=4", nodeDirEnv + "=" + dir}
			if err := hub.Start(); err != nil {
				t.Fatal(err)
			}
			gone := make(chan struct{})
			go func() { _ = hub.Wait(); close(gone) }()
			t.Cleanup(func() {
				_ = syscall.Kill(-hub.Process.Pid, syscall.SIGTERM)
				select {
				case <-gone:
				case <-time.After(15 * time.Second):
				}
				_ = syscall.Kill(-hub.Process.Pid, syscall.SIGKILL) // the hub's own group and nothing else
				<-gone
				if t.Failed() {
					raw, _ := os.ReadFile(log.Name())
					t.Logf("the hub's log ends:\n%s", raw[max(0, len(raw)-6000):])
				}
			})
			wait := func(what string, within time.Duration, cond func() bool) {
				t.Helper()
				for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(100 * time.Millisecond) { // sleep-ok: a test poll interval
					if cond() {
						return
					}
				}
				t.Fatalf("timed out waiting for %s", what)
			}
			var pid int
			wait("the message to be taken", 3*time.Minute, func() bool {
				raw, _ := os.ReadFile(filepath.Join(dir, "asked-by"))
				pid, _ = strconv.Atoi(string(raw))
				return pid > 1
			})
			cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			group, err := syscall.Getpgid(pid)
			if err != nil || !strings.Contains(string(cmdline), work) && !strings.Contains(string(cmdline), "personad") {
				t.Fatalf("process %d is not this drill's manager: %q, %v", pid, cmdline, err)
			}
			t.Logf("killing process %d (%s), group %d, hub %d", pid, strings.ReplaceAll(string(cmdline), "\x00", " "), group, hub.Process.Pid)
			_ = os.Remove(filepath.Join(dir, "hold"))
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if tc.reboot {
				receipts, _ := filepath.Glob(filepath.Join(dir, "receipt-*"))
				for _, r := range receipts {
					_ = os.Remove(r)
				}
			}
			wait("the next manager to settle the message", 4*time.Minute, func() bool { return realSettled(t, manager) })
			n := 0
			for _, it := range readTook(dir) {
				if strings.Contains(it.Item.Text, mark) {
					n++
				}
			}
			(&rig{t: t}).judge("real process killed/"+tc.name, tc.class, n, "")
			res, err := http.Get("http://" + addr + "/api/v1/health")
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("the hub did not outlive its manager: %v", err)
			}
			_ = res.Body.Close()
		})
	}
}

// seedReal makes the hub's and the manager's databases and leaves the message in the manager's, as a manager saves it.
func seedReal(t *testing.T, state string, approval bool) (hubDSN string, manager *db.DB) {
	t.Helper()
	ctx := t.Context()
	base := os.Getenv(dbtest.Env)
	hubDSN, err := dbtest.Clone(ctx, base, "", dbtest.Scratch(base))
	if err != nil {
		t.Fatal(err)
	}
	hub, err := db.Open(ctx, hubDSN, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()
	url, shared, err := owndb.BuiltinDatabase(ctx, state, hubDSN, owndb.ProvisionOwn, t.Logf)
	if err != nil || shared {
		t.Fatalf("the manager's database: shared %v, %v", shared, err)
	}
	pg, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	at := time.Now().UTC().Add(-time.Minute)
	put := func(key string, value any) {
		if err := pg.PutSetting(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	put("assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
	if approval {
		put("assistant.approval_clarifications", []map[string]any{{"id": "ix_1", "machine_id": "server", "session_id": "side", "created_at": at.Add(-time.Minute),
			"kind": "permission", "summary": "Terminal", "status": "approved", "result": "The owner approved it. " + mark, "finalized": true, "updated_at": at}})
	} else {
		put(relayKey, map[string]any{"queue": map[string]any{"side": []map[string]any{{"from": "conv_main", "from_title": "Main", "tool": "conversation_send",
			"text": mark, "hop": 1, "at": at, "queued_at": at}}}})
	}
	return hubDSN, pg
}

func realSettled(t *testing.T, pg *db.DB) bool {
	t.Helper()
	var journal []json.RawMessage
	var doc struct {
		Queue map[string][]json.RawMessage `json:"queue"`
	}
	if _, err := pg.Setting(context.Background(), "assistant.approval_clarifications", &journal); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Setting(context.Background(), relayKey, &doc); err != nil {
		t.Fatal(err)
	}
	return len(journal) == 0 && len(doc.Queue["side"]) == 0
}
