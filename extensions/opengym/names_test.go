package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadNamesCacheWrite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"0025":{"name":"杠铃卧推"}}`))
	}))
	t.Cleanup(srv.Close)

	t.Run("rename failure returns error and cleans up temp file", func(t *testing.T) {
		dir := t.TempDir()
		// A directory at the target path forces os.Rename(tmp, path) to fail portably (including as root).
		if err := os.Mkdir(filepath.Join(dir, namesFile), 0o700); err != nil {
			t.Fatalf("mkdir target: %v", err)
		}

		a := newApp(t.Logf)
		a.dataDir = dir
		a.catalogURL = srv.URL
		a.now = func() time.Time { return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) }
		a.configure(config{ServerURL: "https://gym.example.com", ExerciseNames: true}, fakeToken)

		err := a.loadNames(context.Background())
		if err == nil {
			t.Fatal("loadNames() error = nil when os.Rename fails, want error")
		}
		tmps, globErr := filepath.Glob(filepath.Join(dir, "*.tmp"))
		if globErr != nil {
			t.Fatalf("glob temp files: %v", globErr)
		}
		if len(tmps) != 0 {
			t.Fatalf("temp files left behind after rename failure: %v", tmps)
		}
		if got := a.exName("0025"); got != "杠铃卧推" {
			t.Fatalf("exName(0025) = %q, want %q", got, "杠铃卧推")
		}
	})

	t.Run("success persists cache file without leftover temp files", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

		a := newApp(t.Logf)
		a.dataDir = dir
		a.catalogURL = srv.URL
		a.now = func() time.Time { return now }
		a.configure(config{ServerURL: "https://gym.example.com", ExerciseNames: true}, fakeToken)

		if err := a.loadNames(context.Background()); err != nil {
			t.Fatalf("loadNames() error = %v, want nil", err)
		}
		path := filepath.Join(dir, namesFile)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat cache file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("cache file mode = %o, want 600", perm)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read cache file: %v", err)
		}
		var disk namesOnDisk
		if err := json.Unmarshal(b, &disk); err != nil {
			t.Fatalf("unmarshal cache file: %v", err)
		}
		if disk.ETag != `"v1"` || disk.Source != srv.URL || disk.Names["0025"] != "杠铃卧推" || !disk.Checked.Equal(now) {
			t.Fatalf("unexpected cache contents: %+v", disk)
		}
		tmps, globErr := filepath.Glob(filepath.Join(dir, "*.tmp"))
		if globErr != nil {
			t.Fatalf("glob temp files: %v", globErr)
		}
		if len(tmps) != 0 {
			t.Fatalf("temp files left behind after success: %v", tmps)
		}
	})
}
