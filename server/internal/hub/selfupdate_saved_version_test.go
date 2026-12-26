//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/update"
)

// A version saved before backup policy 11 needs the built-in assistant stopped before the switch, and its computers
// can only be asked through it (#42150): they answer and take no new work first. Whatever goes wrong afterwards, the
// assistant runs again.
func TestSavedVersionAsksBeforeTheAssistantStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("development updates are unsupported on Windows")
	}
	once := []string{"assistant runs", "Box takes no work", "assistant stopped", "switch"}
	for name, tc := range map[string]struct {
		waitsFor string // the computer that the status names while it is busy
		want     []string
	}{
		"every computer is idle":          {want: append(slices.Clone(once), "Other takes no work")},
		"work starts before it stops":     {waitsFor: "Box", want: append(slices.Clone(once), "Other takes no work")},
		"another manager's computer busy": {waitsFor: "Other", want: append(slices.Concat(once, once), "Other takes no work")},
		"the switch fails":                {want: append(slices.Clone(once), "assistant runs")},
	} {
		t.Run(name, func(t *testing.T) {
			h, box, target, _ := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
			u := h.upd
			u.client = newUpdater(h).client
			u.loaded, u.settings.Source, h.build.Commit = true, "web-dev", strings.Repeat("a", 40)
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			var mu sync.Mutex
			var log []string
			say := func(what string) { mu.Lock(); log = append(log, what); mu.Unlock() }
			said := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(log) }

			var runs, boxBusy, otherBusy atomic.Bool
			go func() { // superviseAssistant
				for h.assistantProc.WaitResumed(t.Context()) {
					stop := make(chan struct{})
					if !h.assistantProc.Register(make(chan struct{}), sync.OnceFunc(func() { close(stop) })) {
						continue
					}
					say("assistant runs")
					runs.Store(true)
					select {
					case <-stop:
					case <-t.Context().Done():
						return
					}
					runs.Store(false)
					say("assistant stopped")
					h.assistantProc.Unregister()
				}
			}()
			other := newMachine(h, MachineConfig{ID: "other", Name: "Other", Kind: "ssh"})
			other.online, other.listedOnce, other.owner, other.info = true, true, "m-other", box.info
			other.info.MachineUID = "other"
			h.machines, h.byID["other"] = append(h.machines, other), other
			answers := func(m *Machine, up func() bool, busy *atomic.Bool) {
				m.peer, _ = testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					var req map[string]string
					switch {
					case method != nodeproto.MethodUpdateCheckIdle || json.Unmarshal(raw, &req) != nil || !up():
						return nil, errors.New("nobody passes this on")
					case req["confirm"] != "":
						say(m.name() + " takes no work")
						return map[string]bool{"held": true}, nil
					case busy.Load():
						return map[string]string{"proof": ""}, nil
					}
					if m == box && tc.waitsFor == "Box" && len(said()) == 1 {
						defer busy.Store(true) // right after the first answer
					}
					return map[string]string{"proof": "quiet"}, nil
				}, nil)
			}
			answers(box, runs.Load, &boxBusy)
			answers(other, func() bool { return true }, &otherBusy)

			switched := make(chan struct{})
			idle, release := u.frontWait.Watch(u.canHandoverIdle), u.frontWait.Watch(func() error { return h.verifyIdleRoster(true) })
			u.handover = func(context.Context, string, int64) error {
				say("switch")
				if name == "the switch fails" {
					return errors.New("it does not start")
				}
				if tc.waitsFor == "Other" && len(said()) == len(once) {
					otherBusy.Store(true)
				}
				err := idle() // what the edge asks
				if err == nil {
					err = release()
				}
				if err != nil {
					return fmt.Errorf("%w: %v", hubedge.ErrBusy, err)
				}
				close(switched)
				return nil
			}
			saved := update.DevelopmentVersion{ID: "snapshot-old", Version: "web-dev-old", Build: 202611010001, Commit: strings.Repeat("b", 40)}
			u.devRun = func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, _ map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
				var response any
				switch operation {
				case "backups":
					response = map[string]any{"backups": []update.DevelopmentVersion{saved}}
				case "prepare_backup":
					artifacts := t.TempDir()
					script := fmt.Appendf(nil, "#!/bin/sh\necho %s\necho 'channel release, build %d'\n", saved.Version, saved.Build)
					requireNoError(t, os.WriteFile(filepath.Join(artifacts, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), gz(script), 0o600))
					response = map[string]any{"artifacts": artifacts}
				case "backup":
					response = update.DevelopmentBackup{ID: "snapshot-now", Retained: 3}
				default:
					return nil
				}
				encoded, err := json.Marshal(response)
				return errors.Join(err, json.Unmarshal(encoded, result))
			}
			waitFor(t, "the assistant", runs.Load)
			if w := admissionRequest(h.routes(), http.MethodPost, "/api/v1/hub/update/backups/"+saved.ID+"/apply", h.cfg.Token, nil); w.Code != http.StatusOK {
				t.Fatal(w.Body.String())
			}
			if tc.waitsFor != "" {
				waitFor(t, "the status to name "+tc.waitsFor, func() bool {
					return slices.ContainsFunc(u.view().Busy, func(b busyItem) bool { return b.Machine == tc.waitsFor })
				})
				boxBusy.Store(false)
				otherBusy.Store(false)
			}
			if name == "the switch fails" {
				waitFor(t, "the assistant to run again", func() bool { return u.view().State == "failed" && runs.Load() })
				if b, _ := os.ReadFile(target); !strings.Contains(string(b), "echo old") {
					t.Error("the program was not put back")
				}
			} else {
				awaitDone(t, switched, 5*time.Second, "the switch did not come")
			}
			if got := said(); !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}
