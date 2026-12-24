package claude

import "testing"

func TestC1ApplyPowerShellSettingsPolicy(t *testing.T) {
	t.Run("validates env object", func(t *testing.T) {
		err := ApplyPowerShellSettingsPolicy(map[string]any{"env": "nope"}, "pwsh")
		if err == nil || err.Error() != "Claude settings.env must be an object" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("validates PATH type", func(t *testing.T) {
		err := ApplyPowerShellSettingsPolicy(map[string]any{"env": map[string]any{"PATH": 42}}, "pwsh")
		if err == nil || err.Error() != "Claude settings PATH must be a string" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("pins policy and replaces PATH", func(t *testing.T) {
		settings := map[string]any{"env": map[string]any{"Path": "/old/bin", "KEEP": "yes"}}
		if err := ApplyPowerShellSettingsPolicy(settings, "pwsh"); err != nil {
			t.Fatal(err)
		}
		if settings["defaultShell"] != "powershell" {
			t.Fatalf("defaultShell = %v", settings["defaultShell"])
		}
		env := settings["env"].(map[string]any)
		if env[PowerShellToolEnv] != "1" {
			t.Fatalf("tool env = %v", env[PowerShellToolEnv])
		}
		if _, ok := env["Path"]; ok {
			t.Fatal("case-insensitive old PATH key was not removed")
		}
		path, ok := env["PATH"].(string)
		if !ok || path == "" {
			t.Fatalf("PATH = %#v", env["PATH"])
		}
		if env["KEEP"] != "yes" {
			t.Fatal("unrelated env entry lost")
		}
	})
}
