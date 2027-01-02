package launchers

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
)

// ClaudeFastModeSettings returns a distinct settings file for the initial
// command only. The base settings remain untouched for herdr's automatic resume.
func (n Config) ClaudeFastModeSettings(ctx context.Context, launcher, settings, cwd string) (string, error) {
	fastBytes, _ := json.MarshalIndent(map[string]any{"fastMode": true}, "", "  ")
	if settings == "" {
		if managed, ok := n.managed.Launcher(launcher); ok && !managed.Local {
			ours, err := WriteSettings(n.dir, "fast-mode-settings.json", fastBytes)
			if err != nil {
				return "", err
			}
			return n.ForNative(false).MergeManagedSettings(launcher, managed, ours)
		}
		if own := n.LauncherOwnSettings(ctx, launcher); own != "" {
			ours, err := WriteSettings(n.dir, "fast-mode-settings.json", fastBytes)
			if err != nil {
				return "", err
			}
			return n.ForNative(false).MergeLauncherSettings(launcher, own, ours, cwd)
		}
		if launcher != "claude" && !n.ForNative(false).LocalLauncher(launcher) {
			// A function can append --settings after Persona's. Without seeing it, adding ours would discard the
			// launcher's own settings because Claude Code keeps only the last one.
			probe, err := n.ForNative(false).Probe(ctx, launcher)
			if err != nil {
				return "", fmt.Errorf("inspect launcher settings for fast mode: %w", err)
			}
			if SettingsArg(probe.Args) != "" {
				return "", fmt.Errorf("launcher %q has --settings that cannot be merged for fast mode", launcher)
			}
		}
		return WriteSettings(n.dir, "fast-mode-settings.json", fastBytes)
	}
	base, err := ReadSettings(settings, cwd, n.home)
	if err != nil {
		return "", err
	}
	out, err := json.MarshalIndent(MergeClaudeSettings(base, map[string]any{"fastMode": true}), "", "  ")
	if err != nil {
		return "", err
	}
	name := cmp.Or(launcher, "claude") + "-fast-" + filepath.Base(settings)
	return WriteSettings(n.dir, name, out)
}
