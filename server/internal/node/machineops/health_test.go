package machineops

import (
	"context"
	"os"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

var (
	testOutOfProcesses = proto.MachineProblem{Kind: proto.ProblemProcesses, Severity: proto.ProblemCritical, Used: 2666, Limit: 2666,
		Culprit: "Helper", CulpritCount: 900}
	testLowDisk = proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemWarning, Used: 99 << 30, Limit: 100 << 30,
		Mount: "/", Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome}}
	testFullTemp = proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 8 << 30, Limit: 8 << 30,
		Mount: "/tmp", Holds: []string{proto.DiskHoldsTemp}}
)

func noopLogf(string, ...any) {}

func fakeHealthMonitor(problems []proto.MachineProblem, disk map[string]proto.MachineProblem) (*HealthMonitor, *int) {
	reads := 0
	h := &HealthMonitor{
		Read:     func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace) { reads++; return problems, nil },
		ReadDisk: func(dir, _ string) (proto.MachineProblem, bool) { p, ok := disk[dir]; return p, ok },
	}
	return h, &reads
}

// The sample loop reads the health at most every 30 seconds and sends the same problems in between.
func TestMachineProblemsReadAtMostEveryHealthEvery(t *testing.T) {
	h, reads := fakeHealthMonitor([]proto.MachineProblem{testLowDisk}, nil)
	t0 := time.Unix(1_800_000_000, 0)
	for _, at := range []time.Duration{0, 10 * time.Second, 29 * time.Second} {
		if got := h.Problems(t0.Add(at), "/home/me", "/home/me/.persona", noopLogf); !reflect.DeepEqual(got, []proto.MachineProblem{testLowDisk}) {
			t.Fatalf("at %v: %+v", at, got)
		}
	}
	if *reads != 1 {
		t.Fatalf("%d reads within 30 seconds, want 1", *reads)
	}
	h.Problems(t0.Add(30*time.Second), "/home/me", "/home/me/.persona", noopLogf)
	if *reads != 2 {
		t.Fatalf("%d reads after 30 seconds, want 2", *reads)
	}
}

// The sample's disks come from the health read the problems came from: no read of their own, and they change only
// when that read is taken again.
func TestMachineDisksComeFromTheHealthRead(t *testing.T) {
	var h HealthMonitor
	if got := h.Disks(); got != nil {
		t.Fatalf("disks before any read: %+v", got)
	}
	root := proto.DiskSpace{Mount: "/", Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome}, Free: 40 << 30, Total: 100 << 30}
	reads := 0
	h.Read = func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace) {
		reads++
		d := root
		d.Free -= int64(reads-1) << 30
		return []proto.MachineProblem{testLowDisk}, []proto.DiskSpace{d}
	}
	t0 := time.Unix(1_800_000_000, 0)
	h.Problems(t0, "/home/me", "/home/me/.persona", noopLogf)
	if got := h.Disks(); !reflect.DeepEqual(got, []proto.DiskSpace{root}) || reads != 1 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
	h.Problems(t0.Add(10*time.Second), "/home/me", "/home/me/.persona", noopLogf)
	h.Disks()
	if reads != 1 {
		t.Fatalf("%d reads within 30 seconds, want 1", reads)
	}
	h.Problems(t0.Add(healthEvery), "/home/me", "/home/me/.persona", noopLogf)
	if got := h.Disks(); reads != 2 || len(got) != 1 || got[0].Free != 39<<30 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
}

// The disks checked: Persona's directory first, the latest start directories (newest first, at most 8, each once),
// the home and temporary directories and, on Linux, the root filesystem.
func TestHealthPaths(t *testing.T) {
	var h HealthMonitor
	for i := range 10 {
		h.NoteWorkspace("/work/" + string(rune('a'+i)))
	}
	h.NoteWorkspace("/work/c/")
	got := h.Paths("/home/me", "/home/me/.persona")
	var dirs []string
	for _, p := range got {
		dirs = append(dirs, p.String())
	}
	want := []string{"persona /home/me/.persona", "workspace /work/c", "workspace /work/j", "workspace /work/i",
		"workspace /work/h", "workspace /work/g", "workspace /work/f", "workspace /work/e", "workspace /work/d",
		"home /home/me", "temp " + os.TempDir()}
	if runtime.GOOS == "linux" {
		want = append(want, "system /")
	}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("paths =\n%q\nwant\n%q", dirs, want)
	}
}

// Which problems refuse a start: critical ones that break any start, or a full disk under the start's own directory;
// warnings, a full disk elsewhere and a relative directory's disk do not.
func TestStartHealthBlocking(t *testing.T) {
	ctx := context.Background()
	fullWork := proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 4 << 30, Limit: 4 << 30,
		Mount: "/data", Holds: []string{proto.DiskHoldsWorkspace}}
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name     string
		problems []proto.MachineProblem
		disk     map[string]proto.MachineProblem
		cwd      string
		refused  proto.MachineProblemKind
	}{
		{"nothing wrong", nil, nil, "/data/app", ""},
		{"warnings only", []proto.MachineProblem{testLowDisk, {Kind: proto.ProblemOpenFiles, Severity: proto.ProblemWarning, Used: 930, Limit: 1024}}, nil, "/data/app", ""},
		{"a full temporary disk", []proto.MachineProblem{testFullTemp}, nil, "/data/app", ""},
		{"another Agent's disk full", []proto.MachineProblem{fullWork}, nil, "/srv/other", ""},
		{"this start's disk full", nil, map[string]proto.MachineProblem{"/data/app": fullWork}, "/data/app", proto.ProblemDisk},
		{"this start's disk low", nil, map[string]proto.MachineProblem{"/data/app": {Kind: proto.ProblemDisk, Severity: proto.ProblemWarning}}, "/data/app", ""},
		{"a relative directory is not read", nil, map[string]proto.MachineProblem{"app": fullWork}, "app", ""},
		{"Persona's disk full", []proto.MachineProblem{{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 1, Limit: 1,
			Mount: "/", Holds: []string{proto.DiskHoldsPersona}}}, nil, "", proto.ProblemDisk},
		{"open files at the limit", []proto.MachineProblem{{Kind: proto.ProblemOpenFiles, Severity: proto.ProblemCritical, Used: 1010, Limit: 1024}}, nil, "", proto.ProblemOpenFiles},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := fakeHealthMonitor(c.problems, c.disk)
			blocking := h.StartBlocking(ctx, c.cwd, now, "/home/me", "/home/me/.persona", noopLogf)
			var got proto.MachineProblemKind
			if blocking != nil {
				got = blocking.Kind
			}
			if got != c.refused {
				t.Fatalf("refused for %q, want %q (%+v)", got, c.refused, blocking)
			}
		})
	}
}

// The log says when a problem appears, changes severity or goes away, once each.
func TestHealthChanges(t *testing.T) {
	worse := testLowDisk
	worse.Severity = proto.ProblemCritical
	for _, c := range []struct {
		name          string
		before, after []proto.MachineProblem
		want          []string
	}{
		{"nothing", nil, nil, nil},
		{"appears", nil, []proto.MachineProblem{testLowDisk, testOutOfProcesses}, []string{
			"machine health: disk / (persona, home) has 1024 MiB free of 102400 MiB, warning",
			"machine health: processes 2666 of their limit 2666, critical; Helper holds 900 ended processes it never reaped"}},
		{"unchanged", []proto.MachineProblem{testLowDisk}, []proto.MachineProblem{testLowDisk}, nil},
		{"worse", []proto.MachineProblem{testLowDisk}, []proto.MachineProblem{worse}, []string{
			"machine health: disk / (persona, home) has 1024 MiB free of 102400 MiB, critical"}},
		{"gone", []proto.MachineProblem{testLowDisk, testOutOfProcesses}, []proto.MachineProblem{testOutOfProcesses}, []string{
			"machine health: disk / is fine again"}},
	} {
		if got := netdiag.HealthChanges(c.before, c.after); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
