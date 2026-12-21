//go:build unix

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
)

func TestConfirmedRefreshSurvivesSlotRestart(t *testing.T) {
	home, err := os.MkdirTemp("", "re-")
	requireNoError(t, err)
	defer os.RemoveAll(home)
	t.Setenv("PERSONA_HOME", home)
	requireNoError(t, os.MkdirAll(filepath.Dir(ControlPath()), 0700))
	ln, err := net.Listen("unix", ControlPath())
	requireNoError(t, err)
	defer ln.Close()
	h, _, path, _ := updatingHub(t, newPublisher(t, "v2-202611021700", 202611021700), "release")
	h.slot = &hubedge.Slot{Name: "a"}
	u := h.upd
	u.dir = filepath.Join(home, "update")
	u.self = func() (string, error) { return path, nil }
	confirmations, requests := 0, 0
	u.edgeConfirmed = func() { confirmations++ }
	u.edgeRefresh = func(context.Context, string) error {
		requests++
		if confirmations != 1 {
			t.Errorf("refresh before confirmed restart: %d", confirmations)
		}
		if requests == 1 {
			return hubedge.ErrBusy
		}
		return nil
	}
	record := updateRecord{Result: "updated", Started: time.Now(), Ended: time.Now(), ToBuild: h.build.Number, ToVersion: h.build.Version}
	requireNoError(t, u.record(t.Context(), record))
	stored, err := json.Marshal(u.settings)
	requireNoError(t, err)
	u.settings = updateSettings{}
	requireNoError(t, json.Unmarshal(stored, &u.settings))
	if !u.hasRefreshProof() {
		t.Fatal("no durable proof of the confirmed install")
	}
	u.settings.History = append(u.settings.History, updateRecord{Result: "held"})
	// A previous slot lost its retry after confirmation. The new one sees no pending journal.
	status := hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto, PID: os.Getpid(), Slot: "a", Binary: path, Version: h.build.Version, Build: h.build.Number, RecoveryGate: true, EdgeReplaced: true, EdgeRefresh: true}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var ask hubedge.Msg
			if err = json.NewDecoder(c).Decode(&ask); err == nil && ask.T == hubedge.MsgStatus {
				err = json.NewEncoder(c).Encode(status)
			}
			c.Close()
			if err != nil {
				return
			}
		}
	}()
	defer func() { ln.Close(); <-done }()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	u.refreshEdgeWhenIdle(ctx, true)
	if confirmations != 1 || requests != 2 {
		t.Fatalf("confirmations=%d refresh attempts=%d", confirmations, requests)
	}
	// A new recovery marker appearing during idle wait must stop further attempts.
	u.edgeRefresh = func(context.Context, string) error {
		requests++
		requireNoError(t, update.Save(update.PendingPath(u.dir), update.Pending{ToBuild: 3}))
		return hubedge.ErrBusy
	}
	u.refreshEdgeWhenIdle(ctx, true)
	if confirmations != 2 || requests != 3 || u.checking {
		t.Fatalf("retried through a pending install: %d, %d", confirmations, requests)
	}
	requireNoError(t, os.Remove(update.PendingPath(u.dir)))
	for _, result := range []string{"failed", "rolled_back"} {
		record.Result = result
		requireNoError(t, u.record(t.Context(), record))
		u.refreshEdgeWhenIdle(ctx, true)
		if confirmations != 2 || requests != 3 || u.checking {
			t.Fatalf("%s allowed replay or retained admission", result)
		}
	}
	record.Result = "updated"
	record.Reason = "package recovery required"
	requireNoError(t, u.record(t.Context(), record))
	if u.hasRefreshProof() {
		t.Fatal("incomplete publication recorded a successful refresh")
	}
}

func TestRefreshSettingsReadFailureIsBounded(t *testing.T) {
	h := newTestHub(t)
	store := &updateSettingsErrorStore{readErr: errors.New("offline")}
	h.store = store
	u := h.upd
	u.loaded = false
	u.idleEvery = time.Millisecond
	u.edgeConfirmed = func() { t.Fatal("confirmed without settings") }
	u.edgeRefresh = func(context.Context, string) error { t.Fatal("refreshed without settings"); return nil }
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	u.refreshEdgeWhenIdle(ctx, true)
	if store.reads != 3 || u.checking || u.loaded {
		t.Fatalf("reads=%d checking=%v loaded=%v", store.reads, u.checking, u.loaded)
	}
	store.readErr = nil
	u.refreshEdgeWhenIdle(ctx, true)
	if !u.loaded || store.reads != 4 || u.checking {
		t.Fatalf("could not recover settings: reads=%d loaded=%v", store.reads, u.loaded)
	}
}
