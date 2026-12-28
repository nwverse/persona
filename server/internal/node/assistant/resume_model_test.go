package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeModelVarsReturnsFreshCopy(t *testing.T) {
	first := ClaudeModelVars()
	if len(first) != 5 {
		t.Fatalf("ClaudeModelVars len = %d, want 5", len(first))
	}
	first[0] = "MUTATED"
	second := ClaudeModelVars()
	if second[0] != "ANTHROPIC_MODEL" {
		t.Fatalf("ClaudeModelVars mutated across calls: %q", second[0])
	}
}

func TestResolveResumeModelPrecedenceAndGuards(t *testing.T) {
	readJSON := func(path string) (map[string]any, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	writeJSON := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("non-claude or nil shell is unknown", func(t *testing.T) {
		if m, ok := ResolveResumeModel(NewResumeModelInput("codex", nil, nil, map[string]string{}, nil, "", "", "", "", nil, nil), readJSON); ok || m != "" {
			t.Fatalf("codex got (%q, %v), want (\"\", false)", m, ok)
		}
		if m, ok := ResolveResumeModel(NewResumeModelInput("claude", nil, nil, nil, nil, "", "", "", "", nil, nil), readJSON); ok || m != "" {
			t.Fatalf("nil shell got (%q, %v), want (\"\", false)", m, ok)
		}
	})

	t.Run("explicit model flag lets launcher decide", func(t *testing.T) {
		for _, args := range [][]string{{"-m", "opus"}, {"--model", "opus"}, {"--model=sonnet"}} {
			if m, ok := ResolveResumeModel(NewResumeModelInput("claude", args, nil, map[string]string{}, nil, "", "", "", "", nil, nil), readJSON); !ok || m != "" {
				t.Fatalf("args %v got (%q, %v), want (\"\", true)", args, m, ok)
			}
		}
	})

	t.Run("launcher unset clears shell model env", func(t *testing.T) {
		home := t.TempDir()
		profile := filepath.Join(home, ".claude")
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"model":"sonnet"}`)
		in := NewResumeModelInput(
			"claude", nil, nil,
			map[string]string{"ANTHROPIC_MODEL": "shell-gateway"},
			[]string{"ANTHROPIC_MODEL"},
			t.TempDir(), home, "", profile, nil, nil,
		)
		if m, ok := ResolveResumeModel(in, readJSON); !ok || m != "sonnet" {
			t.Fatalf("got (%q, %v), want (sonnet, true)", m, ok)
		}
	})

	t.Run("higher empty settings env clears lower settings and shell env", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		profile := filepath.Join(home, ".claude")
		writeJSON(t, filepath.Join(cwd, ".claude", "settings.local.json"), `{"env":{"ANTHROPIC_MODEL":""}}`)
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_MODEL":"user-gateway"}}`)
		in := NewResumeModelInput(
			"claude", nil, nil,
			map[string]string{"ANTHROPIC_MODEL": "shell-gateway"},
			nil, cwd, home, "", profile, nil, nil,
		)
		if m, ok := ResolveResumeModel(in, readJSON); !ok || m != "default" {
			t.Fatalf("got (%q, %v), want (default, true)", m, ok)
		}
	})

	t.Run("managed drop-ins override base file in reverse alphabetical order", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		profile := filepath.Join(home, ".claude")
		managedRoot := t.TempDir()
		baseFile := filepath.Join(managedRoot, "managed-settings.json")
		dropInDir := filepath.Join(managedRoot, "managed-settings.d")
		writeJSON(t, baseFile, `{"model":"haiku","env":{"ANTHROPIC_MODEL":"base-gateway"}}`)
		writeJSON(t, filepath.Join(dropInDir, "10-first.json"), `{"model":"sonnet","env":{"ANTHROPIC_MODEL":"first-gateway"}}`)
		writeJSON(t, filepath.Join(dropInDir, "20-second.json"), `{"model":"opus","env":{"ANTHROPIC_MODEL":""}}`)
		writeJSON(t, filepath.Join(dropInDir, ".99-hidden.json"), `{"model":"haiku","env":{"ANTHROPIC_MODEL":"hidden-gateway"}}`)
		if err := os.MkdirAll(filepath.Join(dropInDir, "99-dir.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		in := NewResumeModelInput("claude", nil, nil, map[string]string{}, nil, cwd, home, "", profile, []string{dropInDir}, []string{baseFile})
		if m, ok := ResolveResumeModel(in, readJSON); !ok || m != "opus" {
			t.Fatalf("got (%q, %v), want (opus, true)", m, ok)
		}
	})

	t.Run("invalid settings model returns false", func(t *testing.T) {
		home := t.TempDir()
		profile := filepath.Join(home, ".claude")
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"model":"not a model"}`)
		in := NewResumeModelInput("claude", nil, nil, map[string]string{}, nil, t.TempDir(), home, "", profile, nil, nil)
		if m, ok := ResolveResumeModel(in, readJSON); ok || m != "" {
			t.Fatalf("invalid model got (%q, %v), want (\"\", false)", m, ok)
		}
	})
}
