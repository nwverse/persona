package managedworkspace

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type planDirectoryHostFake struct {
	machine        assistantwire.Device
	online         []assistantwire.Device
	placementOK    map[string]bool
	missing        map[string]bool
	containerOK    bool
	probedMachines []string
}

func (f *planDirectoryHostFake) PlanMachineByName(context.Context, string) (assistantwire.Device, bool) {
	return f.machine, f.machine.ID != ""
}

func (f *planDirectoryHostFake) PlanOnlineDevices(context.Context) []assistantwire.Device {
	return f.online
}

func (f *planDirectoryHostFake) PlanPlacementMatches(_ context.Context, d assistantwire.Device) bool {
	return f.placementOK[d.ID]
}

func (f *planDirectoryHostFake) PlanDirectoryMissing(_ context.Context, machine, dir string) bool {
	f.probedMachines = append(f.probedMachines, machine+"|"+dir)
	return f.missing[dir]
}

func (f *planDirectoryHostFake) PlanCanInferContainer(context.Context) bool { return f.containerOK }

func TestCheckPlanDirectoryBranches(t *testing.T) {
	online := assistantwire.Device{ID: "box", Name: "Box", Reachable: true, Home: "/home/me"}
	tests := []struct {
		name        string
		cwd         string
		machine     string
		mode        string
		declared    bool
		host        *planDirectoryHostFake
		wantKey     string
		wantDir     string
		wantMachine string
		wantProbe   bool
	}{
		{name: "empty cwd", host: &planDirectoryHostFake{}},
		{name: "new workspace replaces cwd", cwd: "/missing", declared: true, mode: assistantwire.WorkspaceModeNew, host: &planDirectoryHostFake{}},
		{name: "explicit offline machine waits", cwd: "/missing", machine: "offline", host: &planDirectoryHostFake{machine: assistantwire.Device{ID: "offline"}}},
		{name: "tilde without home cannot be expanded", cwd: "~/code", machine: "box", host: &planDirectoryHostFake{machine: onlineWithHome(online, "")}},
		{name: "no online placement candidate", cwd: "/missing", host: &planDirectoryHostFake{online: []assistantwire.Device{online}, placementOK: map[string]bool{}}},
		{name: "two online candidates could hold it", cwd: "/missing", host: &planDirectoryHostFake{online: []assistantwire.Device{online, {ID: "other", Reachable: true}}, placementOK: map[string]bool{"box": true, "other": true}}},
		{name: "existing directory", cwd: "/code/app", machine: "box", host: &planDirectoryHostFake{machine: online, missing: map[string]bool{}}, wantProbe: true},
		{name: "missing directory inferred container", cwd: "/obsolete", machine: "box", host: &planDirectoryHostFake{machine: online, missing: map[string]bool{"/obsolete": true}, containerOK: true}, wantProbe: true},
		{name: "missing directory refused", cwd: "/obsolete", machine: "box", host: &planDirectoryHostFake{machine: online, missing: map[string]bool{"/obsolete": true}}, wantKey: "assistant-tasks.placement_directory_missing", wantDir: "/obsolete", wantMachine: "Box", wantProbe: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckPlanDirectory(t.Context(), tc.cwd, tc.machine, tc.mode, tc.declared, tc.host)
			if tc.wantKey == "" {
				if err != nil {
					t.Fatalf("CheckPlanDirectory: %v", err)
				}
			} else {
				var msg *i18n.Message
				if !errors.As(err, &msg) || msg.Key != tc.wantKey {
					t.Fatalf("error = %#v, want key %s", err, tc.wantKey)
				}
				if msg.Args["directory"] != tc.wantDir || msg.Args["machine"] != tc.wantMachine {
					t.Fatalf("args = %#v, want directory %q machine %q", msg.Args, tc.wantDir, tc.wantMachine)
				}
			}
			if got := len(tc.host.probedMachines) > 0; got != tc.wantProbe {
				t.Fatalf("probed = %v, want probe %v", tc.host.probedMachines, tc.wantProbe)
			}
		})
	}
}

func onlineWithHome(d assistantwire.Device, home string) assistantwire.Device {
	d.Home = home
	return d
}
