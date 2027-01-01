package demo

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpWorksEverywhere(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"help"}, {"record", "--help"}, {"check", "-h"}, {"setup", "--help"}} {
		var out, errs bytes.Buffer
		if code := run(context.Background(), args, &out, &errs); code != 0 || !strings.Contains(out.String(), "demo-recorder record") {
			t.Errorf("%v: exit %d %s", args, code, errs.String())
		}
	}
}

func TestForceTouchesOnlyItsOwnName(t *testing.T) {
	needBrowser(t)
	dir := t.TempDir()
	script, other := filepath.Join(dir, "s.json"), filepath.Join(dir, "movie.webm")
	url := site(t, map[string]string{"/{$}": "x"})
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"}]}`), 0o600)
	os.WriteFile(other, []byte("mine"), 0o600)
	var out, errs bytes.Buffer
	if code := run(context.Background(), []string{"record", script, "-o", filepath.Join(dir, "movie.mp4"), "--force"}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	if b, _ := os.ReadFile(other); string(b) != "mine" {
		t.Error("movie.webm is gone")
	}
	os.Mkdir(filepath.Join(dir, "folder.mp4"), 0o700)
	if code := run(context.Background(), []string{"record", script, "-o", filepath.Join(dir, "folder.mp4"), "--force"}, &out, &errs); code != exitScript {
		t.Errorf("a folder was replaced: exit %d", code)
	}
	if code := run(context.Background(), []string{"record", script, "-o", other, "--force"}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	if b, _ := os.ReadFile(other); string(b) == "mine" || len(b) < 1000 {
		t.Error("-o movie.webm did not make a webm")
	}
}
