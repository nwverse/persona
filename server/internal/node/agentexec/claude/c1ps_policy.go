package claude

import (
	"errors"
	"os"
	"strings"
)

// ApplyPowerShellSettingsPolicy changes only the session settings overlay so
// Claude Code runs its shell tools through PowerShell. The user's profile
// files stay untouched. The map is the typed JSON boundary: the caller validates
// and extracts PATH here, and this owns the path decision.
//
// The existing env.PATH entry is removed (case-insensitively) and replaced with
// the resolved PowerShell-aware PATH; defaultShell is pinned to powershell and
// the tool-use env flag is set.
func ApplyPowerShellSettingsPolicy(settings map[string]any, pwsh string) error {
	env, ok := settings["env"].(map[string]any)
	if settings["env"] != nil && !ok {
		return errors.New("Claude settings.env must be an object")
	}
	if env == nil {
		env = map[string]any{}
	}
	settingsPath, hasSettingsPath := "", false
	for key, value := range env {
		if strings.EqualFold(key, "PATH") {
			path, valid := value.(string)
			if !valid {
				return errors.New("Claude settings PATH must be a string")
			}
			settingsPath, hasSettingsPath = path, true
			delete(env, key)
		}
	}
	env[PowerShellToolEnv] = "1"
	env["PATH"] = ResolvePowerShellPath(settingsPath, os.Getenv("PATH"), pwsh, hasSettingsPath)
	settings["env"], settings["defaultShell"] = env, "powershell"
	return nil
}
