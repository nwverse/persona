package demo

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLeftoversOfKilledRuns(t *testing.T) {
	parent, uid := t.TempDir(), os.Getuid()
	orphan := func(name string) string {
		dir := filepath.Join(parent, name)
		os.Mkdir(dir, 0o700)
		os.WriteFile(filepath.Join(dir, lockName), nil, 0o600)
		os.WriteFile(filepath.Join(dir, "frame-000001.jpg"), []byte("x"), 0o600)
		return dir
	}
	gone := orphan("demo-recorder-111")
	keep := []string{orphan("demo-recorder-notes"), orphan("my-demo-recorder-222"), orphan("demo-recorder-333x")}
	noLock := filepath.Join(parent, "demo-recorder-444")
	os.Mkdir(noLock, 0o700)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	os.Mkdir(elsewhere, 0o700)
	os.WriteFile(filepath.Join(elsewhere, lockName), nil, 0o600)
	link := filepath.Join(parent, "demo-recorder-555")
	os.Symlink(elsewhere, link)
	running, err := newWorkDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	keep = append(keep, noLock, elsewhere, link, running.path)
	if n := clearLeftovers(parent, uid+1); n != 0 {
		t.Fatalf("%d directories of another user removed", n)
	}
	if n := clearLeftovers(parent, uid); n != 1 {
		t.Errorf("removed %d, want 1", n)
	}
	if _, err := os.Stat(gone); err == nil {
		t.Error("the killed run's directory is still there")
	}
	for _, dir := range keep {
		if _, err := os.Lstat(dir); err != nil {
			t.Errorf("removed %s", filepath.Base(dir))
		}
	}
	// Its process ends without cleaning up: the lock goes, and so may the directory.
	running.lock.Close()
	if n := clearLeftovers(parent, uid); n != 1 {
		t.Errorf("removed %d after the process ended, want 1", n)
	}
}

// TestChild is the program itself, for tests that kill it.
func TestChild(t *testing.T) {
	if os.Getenv("DEMO_RECORDER_CHILD") == "" {
		t.Skip("only runs as a child")
	}
	os.Exit(Main(strings.Split(os.Getenv("DEMO_RECORDER_CHILD"), "\n"), os.Stdout, os.Stderr))
}

func child(tmp string, args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], "-test.run=^TestChild$")
	c.Env = append(os.Environ(), "TMPDIR="+tmp, "DEMO_RECORDER_CHILD="+strings.Join(args, "\n"))
	return c
}

// shortTemp is for the browser's own sockets, whose paths may not be long.
func shortTemp(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "dr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func workDirs(tmp string) []string {
	out, _ := filepath.Glob(filepath.Join(tmp, "demo-recorder-*"))
	return out
}

func TestKilledRunIsClearedByTheNextOne(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	tmp, dir := shortTemp(t), t.TempDir()
	url := site(t, map[string]string{"/{$}": "x"})
	script := filepath.Join(dir, "s.json")
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"},{"pause":20}]}`), 0o600)
	start := func(args ...string) *exec.Cmd {
		c := child(tmp, args...)
		var said bytes.Buffer
		c.Stdout, c.Stderr = &said, &said
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		for range 100 {
			if f, _ := filepath.Glob(filepath.Join(tmp, "demo-recorder-*", "frame-*")); len(f) > 0 {
				return c
			}
			time.Sleep(100 * time.Millisecond)
		}
		c.Process.Kill()
		c.Wait()
		t.Fatalf("no frame was ever stored: %s", said.String())
		return nil
	}
	c := start("record", script)
	c.Process.Kill()
	c.Wait()
	if len(workDirs(tmp)) != 1 {
		t.Fatalf("expected one orphan: %v", workDirs(tmp))
	}
	orphan := workDirs(tmp)[0]
	time.Sleep(time.Second) // its browser notices and leaves
	if out, err := child(tmp, "record", filepath.Join(dir, "none.json")).CombinedOutput(); err == nil {
		t.Fatalf("%s", out)
	}
	if _, err := os.Stat(orphan); err == nil {
		t.Error("the next start left the killed run's frames")
	}
	// Ctrl+\ is an ordinary way to stop.
	c = start("record", script)
	c.Process.Signal(syscall.SIGQUIT)
	c.Wait()
	if c.ProcessState.ExitCode() != 130 || len(workDirs(tmp)) != 0 {
		t.Errorf("SIGQUIT: exit %d, left %v", c.ProcessState.ExitCode(), workDirs(tmp))
	}
}

func TestClosedPipe(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	tmp, dir := shortTemp(t), t.TempDir()
	url := site(t, map[string]string{"/{$}": "x"})
	script := filepath.Join(dir, "s.json")
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"}]}`), 0o600)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := child(tmp, "record", script)
	c.Stdout, c.Stderr = w, w
	r.Close() // whoever was reading has left
	if err := c.Run(); err != nil {
		t.Errorf("a closed pipe broke the recording: %v", err)
	}
	w.Close()
	if _, err := os.Stat(filepath.Join(dir, "s.mp4")); err != nil || len(workDirs(tmp)) != 0 {
		t.Errorf("video: %v, left behind: %v", err, workDirs(tmp))
	}
}

func TestDownloadLeftoversAreCleared(t *testing.T) {
	home := t.TempDir()
	body := makeZip(t, map[string]string{"d/chrome-headless-shell": "#!/bin/sh\n"})
	srv, f := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
	half, err := newWorkDir(home)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(half.path, "download-1"), make([]byte, 1000), 0o600)
	half.lock.Close() // killed half way
	t.Setenv("DEMO_RECORDER_HOME", home)
	var out, errs bytes.Buffer
	run(context.Background(), []string{"setup"}, &out, &errs)
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if _, err := installBrowser(context.Background(), f, testPin(srv.URL+"/a.zip", body), home); err != nil {
		t.Fatal(err)
	}
	if left := workDirs(home); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}
