package assistant

import (
	"maps"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/node/localext"
)

// ApplyUserSetup keeps Claude Code from loading the home project's instructions
// in a private assistant profile. The conversation keeps its own settings and
// inherits only the skills the user turned off in their usual profile.
func (d Profiles) ApplyUserSetup(s map[string]any, cwd, profile string) {
	if !d.Private(profile) {
		return
	}
	excludes, _ := s["claudeMdExcludes"].([]any)
	homes := []string{d.home}
	if real, err := filepath.EvalSymlinks(d.home); err == nil && real != filepath.Clean(d.home) {
		homes = append(homes, real)
	}
	for _, home := range homes {
		for _, f := range []string{filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(home, ".claude", "rules", "**")} {
			if !slices.Contains(excludes, any(f)) {
				excludes = append(excludes, f)
			}
		}
	}
	s["claudeMdExcludes"] = excludes
	if off := d.privateSkillsOff(profile, cwd); len(off) > 0 {
		overrides := section(s, "skillOverrides")
		for name, value := range off {
			if _, set := overrides[name]; !set {
				overrides[name] = value
			}
		}
	}
}

// UserSkillsOff gives the skill catalog the same inherited switches as a start.
func (d Profiles) UserSkillsOff(profile, cwd string) map[string]any {
	if !d.Private(profile) {
		return nil
	}
	return d.privateSkillsOff(profile, cwd)
}

func (d Profiles) privateSkillsOff(profile, cwd string) map[string]any {
	user, err := localext.ReadClaudeSettingsFile(filepath.Join(d.UserDir(), "settings.json"))
	if err != nil {
		return nil
	}
	values, _ := user["skillOverrides"].(map[string]any)
	own := []string{filepath.Join(profile, "settings.json")}
	if cwd != "" {
		own = append(own, filepath.Join(cwd, ".claude", "settings.json"), filepath.Join(cwd, ".claude", "settings.local.json"))
	}
	for _, file := range own {
		if s, err := localext.ReadClaudeSettingsFile(file); err == nil {
			ours, _ := s["skillOverrides"].(map[string]any)
			for name := range ours {
				delete(values, name)
			}
		}
	}
	maps.DeleteFunc(values, func(_ string, value any) bool { return value != "off" })
	if len(values) == 0 {
		return nil
	}
	return values
}
