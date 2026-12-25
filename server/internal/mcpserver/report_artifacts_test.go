package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportArtifactArgsLocalResolutionAndSymlinkBoundary(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(workspace, "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	inWorkspaceFile := filepath.Join(workspace, "reports", "result.txt")
	if err := os.WriteFile(inWorkspaceFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret-escape-7711.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink staying inside workspace (allowed).
	inWorkspaceLink := filepath.Join(workspace, "alias.txt")
	if err := os.Symlink(inWorkspaceFile, inWorkspaceLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// Direct file symlink escaping workspace (must be refused).
	escapeFileLink := filepath.Join(workspace, "escape-file-7711.txt")
	if err := os.Symlink(outsideFile, escapeFileLink); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory escaping workspace (must be refused even for non-existent child).
	escapeDirLink := filepath.Join(workspace, "escape-dir-7711")
	if err := os.Symlink(outside, escapeDirLink); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing outside workspace (must be refused).
	danglingLink := filepath.Join(workspace, "dangling-7711.txt")
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), danglingLink); err != nil {
		t.Fatal(err)
	}

	realInFile, err := filepath.EvalSymlinks(inWorkspaceFile)
	if err != nil {
		t.Fatal(err)
	}

	makePayload := func(kind, path, machineID string) json.RawMessage {
		art := map[string]any{"kind": kind, "path": path}
		if machineID != "" {
			art["machine_id"] = machineID
		}
		raw, err := json.Marshal(map[string]any{
			"kind": "done",
			"text": "completed",
			"criteria": []map[string]any{{
				"number":    1,
				"state":     "met",
				"evidence":  "attached",
				"artifacts": []map[string]any{art},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	extractPath := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var out struct {
			Criteria []struct {
				Artifacts []struct {
					Path string `json:"path"`
				} `json:"artifacts"`
			} `json:"criteria"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out.Criteria[0].Artifacts[0].Path
	}

	t.Run("resolves existing workspace-relative file", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "./reports/result.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != realInFile {
			t.Fatalf("resolved path = %q, want %q", p, realInFile)
		}
	})

	t.Run("resolves symlink staying inside workspace", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload(" FILE ", "alias.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != realInFile {
			t.Fatalf("resolved symlink path = %q, want %q", p, realInFile)
		}
	})

	t.Run("leaves nonexistent clean relative path for hub workspace check", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "reports/other.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != "reports/other.txt" {
			t.Fatalf("path = %q, want untouched relative path", p)
		}
	})

	t.Run("leaves remote machine relative path untouched for hub refusal", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "reports/result.txt", "remote-box"), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != "reports/result.txt" {
			t.Fatalf("remote path = %q, want untouched", p)
		}
	})

	for _, tc := range []struct {
		name     string
		path     string
		wantPart string
	}{
		{"parent traversal", "../outside/secret-escape-7711.txt", "absolute file path required"},
		{"tilde home", "~/secret-escape-7711.txt", "absolute file path required"},
		{"dot only", ".", "absolute file path required"},
		{"control character", "reports/secret-escape-7711\n.txt", "control characters"},
		{"direct file symlink escape", "escape-file-7711.txt", "symlink outside the workspace"},
		{"parent directory symlink escape with nonexistent child", "escape-dir-7711/new-file.txt", "symlink outside the workspace"},
		{"dangling symlink escape", "dangling-7711.txt", "unresolvable symlink"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err := reportArtifactArgs(makePayload("image", tc.path, ""), workspace)
			if err == nil {
				t.Fatal("expected refusal")
			}
			if !strings.Contains(err.Error(), tc.wantPart) {
				t.Errorf("error %q missing %q", err.Error(), tc.wantPart)
			}
			if strings.Contains(err.Error(), "7711") {
				t.Errorf("error leaked caller path: %v", err)
			}
		})
	}
}
