package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestToolSearchForPolicyMatrix(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		known    bool
		own      bool
		refused  bool
		wantEnv  string
		wantOff  bool
	}{
		{"refused beats own and anthropic", "", true, true, true, "false", true},
		{"refused beats unknown", "https://gw.example", false, false, true, "false", true},
		{"own leaves unset", "", true, true, false, "", false},
		{"unknown leaves unset", "https://gw.example", false, false, false, "", false},
		{"anthropic default empty enables", "", true, false, false, "true", false},
		{"anthropic official URL enables", "https://api.anthropic.com", true, false, false, "true", false},
		{"third-party gateway disables", "https://gw.example", true, false, false, "false", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ToolSearchFor(tc.endpoint, tc.known, tc.own, tc.refused)
			if got.Env() != tc.wantEnv || got.ForceOff() != tc.wantOff {
				t.Fatalf("ToolSearchFor(%q, known=%v, own=%v, refused=%v) = (%q, %v), want (%q, %v)",
					tc.endpoint, tc.known, tc.own, tc.refused, got.Env(), got.ForceOff(), tc.wantEnv, tc.wantOff)
			}
		})
	}
}

func TestToolSearchRefusalBookIsolationAndConcurrency(t *testing.T) {
	book := NewToolSearchRefusalBook()
	const gw1 = "https://gw1.example"
	const gw2 = "https://gw2.example"

	if !book.Note("/dir1", "gw", "m1", gw1) {
		t.Fatal("first refusal must report news")
	}
	if book.Note("/dir1", "gw", "m1", gw1) {
		t.Fatal("duplicate refusal for same endpoint must not report news")
	}
	if !book.Refused("/dir1", "gw", "m1", gw1) {
		t.Fatal("recorded refusal must match")
	}
	if book.Refused("/dir2", "gw", "m1", gw1) {
		t.Fatal("refusal leaked across node directories")
	}
	if book.Refused("/dir1", "gw", "m2", gw1) {
		t.Fatal("refusal leaked across models")
	}
	if book.Refused("/dir1", "gw", "m1", gw2) {
		t.Fatal("refusal matched different endpoint")
	}
	if !book.Note("/dir1", "gw", "m1", gw2) {
		t.Fatal("refusal on changed endpoint must report news")
	}
	if book.Refused("/dir1", "gw", "m1", gw1) || !book.Refused("/dir1", "gw", "m1", gw2) {
		t.Fatal("endpoint update did not replace prior refusal")
	}

	// Concurrent reads/writes under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				book.Note("/dir1", "gw", "m-race", gw1)
				_ = book.Refused("/dir1", "gw", "m-race", gw1)
			}
		}()
	}
	wg.Wait()

	if !ToolSearchStale("claude", false, true) {
		t.Fatal("claude process without forceOff on refused endpoint must be stale")
	}
	if ToolSearchStale("claude", true, true) || ToolSearchStale("codex", false, true) || ToolSearchStale("claude", false, false) {
		t.Fatal("ToolSearchStale reported false positive")
	}
}

func TestClaudeEndpointLayersAndManagedPolicyForToolSearch(t *testing.T) {
	home, cwd, profile := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readEnv := func(arg, _, _ string) (map[string]string, error) {
		b, err := os.ReadFile(arg)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Env map[string]any `json:"env"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
		out := make(map[string]string, len(doc.Env))
		for k, v := range doc.Env {
			switch x := v.(type) {
			case string:
				out[k] = x
			case bool:
				if x {
					out[k] = "true"
				} else {
					out[k] = "false"
				}
			}
		}
		return out, nil
	}
	write(filepath.Join(home, "own.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://own.example.com"}}`)
	write(filepath.Join(cwd, ".claude", "settings.local.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://local.example.com"}}`)
	write(filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://user.example.com","ENABLE_TOOL_SEARCH":true}}`)
	shell := map[string]string{"ANTHROPIC_BASE_URL": "https://shell.example.com"}

	noManaged := func() []string { return nil }
	for _, tc := range []struct {
		name    string
		p       ProbeEnv
		own     string
		profile string
		local   bool
		want    string
		ownTS   bool
	}{
		{"own settings", NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://env.example.com"}, shell, nil), filepath.Join(home, "own.json"), profile, true, "https://own.example.com", true},
		{"project local", NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://env.example.com"}, shell, nil), "", profile, true, "https://local.example.com", true},
		{"user settings", NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://env.example.com"}, shell, nil), "", profile, false, "https://user.example.com", true},
		{"launcher env", NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://env.example.com"}, shell, nil), "", t.TempDir(), false, "https://env.example.com", false},
		{"empty env is anthropic", NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": ""}, shell, nil), "", t.TempDir(), false, "", false},
		{"shell env", NewProbeEnv(nil, map[string]string{}, shell, nil), "", t.TempDir(), false, "https://shell.example.com", false},
		{"shell unset by launcher", NewProbeEnv(nil, map[string]string{}, shell, []string{"ANTHROPIC_BASE_URL"}), "", t.TempDir(), false, "", false},
		{"launcher exports tool search", NewProbeEnv(nil, map[string]string{"ENABLE_TOOL_SEARCH": "true"}, map[string]string{}, nil), "", t.TempDir(), false, "", true},
	} {
		dir := cwd
		if !tc.local {
			dir = t.TempDir()
		}
		got, ownTS := ClaudeEndpoint(tc.p, tc.own, tc.profile, dir, home, ToolSearchEnv, readEnv, noManaged)
		if got != tc.want || ownTS != tc.ownTS {
			t.Errorf("%s: (%q, %v), want (%q, %v)", tc.name, got, ownTS, tc.want, tc.ownTS)
		}
	}

	// Managed policy sits above every other layer.
	policy := filepath.Join(t.TempDir(), "managed-settings.json")
	write(policy, `{"env":{"ANTHROPIC_BASE_URL":"https://policy.example.com","ENABLE_TOOL_SEARCH":"true"}}`)
	got, ownTS := ClaudeEndpoint(
		NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://env.example.com"}, map[string]string{}, nil),
		filepath.Join(home, "own.json"),
		t.TempDir(),
		t.TempDir(),
		home,
		ToolSearchEnv,
		readEnv,
		func() []string { return []string{policy} },
	)
	if got != "https://policy.example.com" || !ownTS {
		t.Fatalf("managed policy: (%q, %v), want (https://policy.example.com, true)", got, ownTS)
	}
}
