package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// updatingHub is a hub of build 202611021500 that updates from p, running target (its "binary"), with one machine.
// execs returns a copy of the paths the hub exec'd so far: the update runs exec on its own goroutine.
func updatingHub(t *testing.T, p *fakePublisher, channel string) (*Hub, *Machine, string, func() []string) {
	t.Helper()
	h := newTestHub(t)
	h.build = update.Make("v1-202611021500", channel, "202611021500", p.srv.URL+"/dl")
	h.version = h.build.Version
	u := h.upd
	u.client = p.srv.Client()
	u.idleEvery, u.confirmIn, u.manualIdle = 20*time.Millisecond, 300*time.Millisecond, 2*time.Second
	target := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	u.target = func() (string, error) { return target, nil }
	u.services = serviceFinder{} // not this computer's
	var mu sync.Mutex
	var execd []string
	u.exec = func(path string) error { mu.Lock(); execd = append(execd, path); mu.Unlock(); return nil }
	execs := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(execd) }
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "ssh"})
	m.online, m.listedOnce, m.info.MachineUID = true, true, "box"
	m.peer, _ = testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req map[string]string
		if method != nodeproto.MethodUpdateCheckIdle || json.Unmarshal(raw, &req) != nil || req["machine_uid"] != "box" {
			return nil, errors.New("not an idle check")
		}
		if req["confirm"] == "" {
			return map[string]string{"proof": "quiet"}, nil
		}
		return map[string]bool{"held": req["confirm"] == "quiet"}, nil
	}, nil)
	h.machines, h.byID["box"] = append(h.machines, m), m
	return h, m, target, execs
}

func setSessions(m *Machine, ss ...proto.Session) {
	m.mu.Lock()
	m.sessions = ss
	m.mu.Unlock()
}
