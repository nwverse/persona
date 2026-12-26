package agyprocs

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	one = "aaaaaaaa-1111-4222-8333-444444444444"
	two = "bbbbbbbb-1111-4222-8333-444444444444"
)

func TestLookOf(t *testing.T) {
	agy := func(pid int, at int64, names ...string) process { return process{pid: pid, at: at, names: names} }
	command := func(pid, parent int, at int64, id string) process {
		return process{pid: pid, parent: parent, at: at, names: []string{"bash", "-c"}, conversation: id, known: true}
	}
	for name, tc := range map[string]struct {
		all  []process
		want look
	}{
		"nothing runs": {nil, look{Commands: map[string][]int64{}}},
		"the longest running agy counts, by its own name or by that of the program it is started with": {
			[]process{agy(1, 50, "bash"), agy(2, 30, "/opt/bin/agy.real"), agy(3, 20, "node", "/opt/bin/start-it"), agy(4, 40, "AGY.exe")},
			look{OldestAgy: &started{PID: 3, At: 20}, Commands: map[string][]int64{}}},
		"a command is listed once, whatever it starts itself, each conversation by itself": {
			[]process{command(10, 1, 100, one), command(11, 10, 101, one), command(12, 11, 102, one), command(13, 10, 103, two), command(14, 1, 104, one)},
			look{Commands: map[string][]int64{one: {100, 104}, two: {103}}}},
		"what does not say whose it is is listed whatever started it": {
			[]process{command(1, 0, 5, ""), command(20, 1, 200, "")}, look{Commands: map[string][]int64{"": {5, 200}}}},
		"a script by the name of agy is a command too": {
			[]process{{pid: 30, parent: 1, at: 300, names: []string{"node", "agy_check.js"}, conversation: one, known: true}},
			look{OldestAgy: &started{PID: 30, At: 300}, Commands: map[string][]int64{one: {300}}}},
	} {
		if got := lookOf(tc.all, true, "/usr/local/bin/start-it"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := lookOf([]process{command(10, 1, 100, one)}, false, "agy"); got.Commands != nil {
		t.Errorf("commands are claimed where they cannot be told: %+v", got)
	}
}

// start runs a program with env until the test ends.
func start(t *testing.T, env string, words ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(words[0], words[1:]...)
	c.Env = append(os.Environ(), env)
	c.SysProcAttr = osproc.GroupAttr() // what it starts itself ends with it
	if err := c.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = osproc.StopGroup(c.Process.Pid, true); _ = c.Process.Kill(); _ = c.Wait() })
	return c
}

func written(t *testing.T, program string) (l look) {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, program); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// On the real system: a program by the name that Antigravity is started with.
func TestWriteFindsTheProgram(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if Write(&bytes.Buffer{}, "agy") == nil {
			t.Fatal("something is claimed where nothing is known")
		}
		return
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	program := filepath.Join(t.TempDir(), "started-as")
	if err := os.Symlink(sleep, program); err != nil {
		t.Fatal(err)
	}
	before := written(t, program).OldestAgy // an agy of whoever runs the test may run too: then only that one is told
	agy := start(t, "X=1", program, "60")
	eventually(t, "it is not found", func() bool {
		l := written(t, program)
		if (l.Commands == nil) != (runtime.GOOS == "darwin") {
			t.Fatalf("commands %v", l.Commands)
		}
		return l.OldestAgy != nil && (l.OldestAgy.PID == agy.Process.Pid || before != nil && l.OldestAgy.PID == before.PID)
	})
}

// BenchmarkWrite is one scan, without the start of the program that does it.
func BenchmarkWrite(b *testing.B) {
	for b.Loop() {
		if err := Write(&bytes.Buffer{}, "agy"); err != nil {
			b.Skip(err)
		}
	}
}
