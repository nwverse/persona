package node

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIncompleteWriterScanKeepsStalledRollout(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "11", "05")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour)
	path := filepath.Join(dir, "rollout-synthetic-"+remoteRaw+".jsonl")
	stamp := at.Format(time.RFC3339)
	raw := `{"timestamp":"` + stamp + `","type":"session_meta","payload":{"id":"` + remoteRaw + `","cwd":"/work"}}` + "\n" + `{"timestamp":"` + stamp + `","type":"event_msg","payload":{"type":"task_started"}}` + "\n"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	complete, listed := true, true
	n.codices.checked = func() ([]codexProcess, bool) {
		if !listed {
			return nil, complete
		}
		return []codexProcess{{pid: os.Getpid(), home: home, endpoint: "stdio://"}}, complete
	}
	n.discoverCodex()
	id := n.registerCodex(home, remoteRaw, path)
	assertStatus := func(want string) {
		t.Helper()
		for _, s := range n.codexSessions(map[string]bool{}) {
			if s.SessionID != id {
				continue
			}
			if s.Status != want || s.Capabilities.Send {
				t.Fatalf("status=%q want=%q send=%t", s.Status, want, s.Capabilities.Send)
			}
			return
		}
		t.Fatal("rollout omitted")
	}
	assertStatus(proto.StatusUnknown)
	listed, complete = false, false
	n.discoverCodex()
	assertStatus(proto.StatusUnknown)
	if !n.sessionListIncomplete(nil, true) || !n.listIncomplete.Load() || !n.codexLiveCannotQuit(id) {
		t.Fatal("partial sample retired the holder or allowed a switch")
	}
	complete = true
	n.discoverCodex()
	assertStatus(proto.StatusOffline)
	if n.sessionListIncomplete(nil, true) || n.listIncomplete.Load() || n.codexLiveCannotQuit(id) {
		t.Fatal("complete sample did not recover")
	}
}

func TestIncompleteWriterScanCannotRetireOrReauthorize(t *testing.T) {
	n := remoteTestNode(t)
	r := n.codices
	publish := func(seq uint64, complete bool, holders, endpoints map[string]string, quit map[string]bool) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if seq > r.writerScan {
			r.writerScan = seq
		}
		return r.publishWritersLocked(seq, complete, holders, endpoints, quit)
	}
	publish(1, true, map[string]string{"old": codexHolderCLI}, map[string]string{"old": "stale"}, map[string]bool{"old": true})
	before := r.writers
	publish(3, false, map[string]string{"new": codexHolderCLI}, map[string]string{}, map[string]bool{"new": true})
	if publish(2, true, map[string]string{}, nil, nil) || !n.writersIncomplete(nil) || len(r.liveRollouts) != 2 || len(r.liveEndpoints) != 0 || !n.codexLiveCannotQuit("old") || !n.codexLiveCannotQuit("new") {
		t.Fatal("partial or out-of-order discovery lost evidence or granted control")
	}
	during := r.writers
	publish(4, true, map[string]string{}, nil, nil)
	if n.writersIncomplete(nil) || len(r.liveRollouts) != 0 {
		t.Fatal("complete snapshot did not clear uncertainty")
	}
	for _, snap := range []codexWriterSnapshot{before, during} {
		if !n.sessionListIncomplete(&codexListPass{writers: &snap}, false) {
			t.Fatal("accepted a superseded list")
		}
	}
}

func TestIncompleteWriterScanOverlappingDiscovery(t *testing.T) {
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	r := n.codices
	started, finish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r.checked = func() ([]codexProcess, bool) {
		switch calls.Add(1) {
		case 1:
			close(started)
			<-finish
			return nil, false
		case 2:
			return []codexProcess{{home: home, desktop: true, endpoint: "stdio://"}, {home: home, pane: "one"}}, true
		case 3:
			return nil, false
		default:
			return nil, true
		}
	}
	go func() { defer close(done); n.discoverCodex() }()
	<-started
	if !n.sessionListIncomplete(nil, false) {
		t.Error("pending scan counted as complete")
	}
	n.discoverCodex()
	close(finish)
	<-done
	if n.sessionListIncomplete(nil, false) || !r.desktopHomes[home] || !r.stdioHomes[home] || r.liveHomeProcs[home] != 2 || len(r.byPane) != 1 {
		t.Fatal("late partial discovery erased newer observations")
	}
	n.discoverCodex()
	if !n.sessionListIncomplete(nil, false) || !r.desktopHomes[home] || !r.stdioHomes[home] || len(r.byPane) != 0 {
		t.Fatal("partial discovery dropped a conflict or reused pane control")
	}
	n.discoverCodex()
	if n.sessionListIncomplete(nil, false) || r.desktopHomes[home] || r.stdioHomes[home] || len(r.liveHomeProcs) != 0 {
		t.Fatal("complete discovery did not retire holders")
	}
}
