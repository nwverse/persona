package hub

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestControlledHubConfirmsBeforeAnExternalManagersMachineReturns(t *testing.T) {
	publisher := newPublisher(t, "v2-202611021700", 202611021700)
	h, node, bin, execs := updatingHub(t, publisher, "release")
	h.devices.kept = map[string]string{"box": "m-external"}
	h.version = "v2-202611021700"
	online := h.upd.onlineIDs()
	if !slices.Equal(online, []string{"box"}) || !slices.Equal(h.upd.controlledConfirmationMachines([]string{"box", "builtin"}), []string{"builtin"}) {
		t.Fatal("confirmation must retain the built-in dependency and release external Managers")
	}
	node.mu.Lock()
	node.online = false
	node.mu.Unlock()
	if !slices.Equal(h.upd.offline(online), []string{"box"}) {
		t.Fatal("the ordinary confirmation must still wait for the external machine")
	}
	state := installState(h.upd.dir)
	candidate := installupgrade.NewCandidateID()
	intent, err := installupgrade.NewSwitchIntent(candidate, state.BackupPath(candidate, time.Now()), []string{"hub"}, []string{bin + ".prev"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := state.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordCommitted(id); err != nil {
		t.Fatal(err)
	}
	pending := update.Pending{FromVersion: "v1-202611021500", ToVersion: h.version, ToBuild: 202611021700, Started: time.Now(),
		Target: bin, Prev: bin + ".prev", Online: h.upd.controlledConfirmationMachines(online), ControlledAttempt: id.String(), ControlledReady: true}
	path := update.PendingPath(h.upd.dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(path, pending); err != nil {
		t.Fatal(err)
	}
	h.upd.confirm(t.Context(), pending)
	if !h.upd.view().Confirmed || len(execs()) != 0 {
		t.Fatal("a committed Hub waited for a machine whose Manager follows after confirmation")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Hub pending marker remained: %v", err)
	}
}
