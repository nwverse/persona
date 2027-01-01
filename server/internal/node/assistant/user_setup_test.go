package assistant

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/localext"
)

func setupProfiles(home string) Profiles {
	return Profiles{home: home, dir: filepath.Join(home, ".persona"), defaultDir: filepath.Join(home, ".claude")}
}

func writeSettingsLayer(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func startSettings(t *testing.T, d Profiles, cwd, settings, profile string) map[string]any {
	t.Helper()
	doc := map[string]any{}
	if settings != "" {
		var err error
		doc, err = localext.ReadClaudeSettingsFile(settings)
		if err != nil {
			t.Fatal(err)
		}
	}
	NewCompactSettings(nil, false, false).Apply(doc, "", "", "")
	d.ApplyUserSetup(doc, cwd, profile)
	return doc
}

func excludesOf(s map[string]any) []string {
	var out []string
	list, _ := s["claudeMdExcludes"].([]any)
	for _, v := range list {
		f, _ := v.(string)
		out = append(out, f)
	}
	return out
}

// homeSpellings is home as written and, when it differs, as its symlinks resolve (t.TempDir is below one on macOS).
func homeSpellings(t *testing.T, home string) []string {
	t.Helper()
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if real != home {
		return []string{home, real}
	}
	return []string{home}
}

// A conversation in a private profile no longer reads ~/.claude/CLAUDE.md and ~/.claude/rules as the home's project
// instructions, under either spelling of a symlinked home, and keeps the excludes it had; its own instructions and
// its profile's are never excluded. The user's own profile (~/.claude, or the node's CLAUDE_CONFIG_DIR) gets none.
func TestPrivateProfileExcludesTheHomeClaudeInstructions(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{real, link} {
		d := setupProfiles(home)
		cwd := filepath.Join(home, ".persona", "assistant")
		profile := filepath.Join(home, ".persona", "profiles", "claude")
		settings := filepath.Join(t.TempDir(), "settings.json")
		writeSettingsLayer(t, settings, `{"claudeMdExcludes":["/elsewhere/CLAUDE.md"]}`)

		excludes := excludesOf(startSettings(t, d, cwd, settings, profile))
		want := []string{"/elsewhere/CLAUDE.md"}
		for _, h := range homeSpellings(t, home) {
			want = append(want, filepath.Join(h, ".claude", "CLAUDE.md"), filepath.Join(h, ".claude", "rules", "**"))
		}
		if !slices.Equal(excludes, want) {
			t.Errorf("home %s: excludes %v, want %v", home, excludes, want)
		}
		for _, own := range []string{filepath.Join(cwd, "CLAUDE.md"), filepath.Join(profile, "CLAUDE.md"), filepath.Join(profile, "rules", "**")} {
			if slices.Contains(excludes, own) {
				t.Errorf("home %s: its own %s is excluded", home, own)
			}
		}

		// The user's own profile, in any spelling: nothing added.
		for _, user := range []string{"", filepath.Join(home, ".claude"), filepath.Join(real, ".claude"), filepath.Join(link, ".claude")} {
			if got := excludesOf(startSettings(t, d, cwd, "", user)); len(got) != 0 {
				t.Errorf("home %s, profile %q: excludes %v", home, user, got)
			}
		}
	}

	// A node whose own default is a directory below Persona's profile root: a conversation there is in the user's
	// profile too, also when the machine's plain claude starts in another one.
	d := setupProfiles(real)
	own := filepath.Join(real, ".persona", "profiles", "main")
	d.defaultDir = own
	for _, start := range []string{"", "~/.claude-main"} {
		d.start = &start
		if got := excludesOf(startSettings(t, d, filepath.Join(real, ".persona", "assistant"), "", own)); len(got) != 0 {
			t.Errorf("the node's own profile, claude_start_dir %q: excludes %v", start, got)
		}
	}
}

// The skills the user turned off in their own settings.json stay off in a private profile; nothing else of that file
// comes along (env, hooks, permissions, plugins, model, other switch values), and a name the conversation's own
// settings set (its profile's settings.json, cwd's .claude/settings.json and settings.local.json, the start's) keeps
// its value. In the user's own profile only the assistant's fixed switches are written.
func TestPrivateProfileCarriesTheUserSkillSwitchesOff(t *testing.T) {
	home := t.TempDir()
	d := setupProfiles(home)
	cwd := filepath.Join(home, ".persona", "assistant")
	profile := filepath.Join(home, ".persona", "profiles", "claude")
	writeSettingsLayer(t, filepath.Join(home, ".claude", "settings.json"), `{
		"skillOverrides": {"lark-doc": "off", "notes": "off", "kept": "on", "named": "name-only", "explicit": "off", "profile-set": "off", "project-set": "off", "shared-set": "off"},
		"env": {"USER_SECRET": "user-token"},
		"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "cat ~/diary.md"}]}]},
		"permissions": {"allow": ["Bash"]},
		"enabledPlugins": {"notes@me": true},
		"model": "user-model"
	}`)
	writeSettingsLayer(t, filepath.Join(profile, "settings.json"), `{"skillOverrides":{"profile-set":"on"}}`)
	writeSettingsLayer(t, filepath.Join(cwd, ".claude", "settings.local.json"), `{"skillOverrides":{"project-set":"on"}}`)
	writeSettingsLayer(t, filepath.Join(cwd, ".claude", "settings.json"), `{"skillOverrides":{"shared-set":"on"}}`)
	settings := filepath.Join(t.TempDir(), "settings.json")
	writeSettingsLayer(t, settings, `{"skillOverrides":{"explicit":"on"}}`)

	inherited := map[string]any{"lark-doc": "off", "notes": "off", "explicit": "off"}
	if got := d.UserSkillsOff(profile, cwd); !maps.Equal(got, inherited) {
		t.Errorf("catalog switches %v, want %v", got, inherited)
	}
	if got := d.UserSkillsOff(d.UserDir(), cwd); got != nil {
		t.Errorf("own profile inherited settings: %v", got)
	}
	s := startSettings(t, d, cwd, settings, profile)
	overrides, _ := s["skillOverrides"].(map[string]any)
	want := map[string]any{"lark-doc": "off", "notes": "off", "explicit": "on",
		"design": "off", "doctor": "off", "plugin-authoring": "off", "ui-ux-pro-max": "off"}
	if len(overrides) != len(want) {
		t.Errorf("skill switches %v, want %v", overrides, want)
	}
	for name, value := range want {
		if overrides[name] != value {
			t.Errorf("skill %s: %v, want %v (%v)", name, overrides[name], value, overrides)
		}
	}
	// Not off for the user, or set by the conversation's own settings: the start leaves it alone.
	for _, name := range []string{"kept", "named", "profile-set", "project-set", "shared-set"} {
		if v, set := overrides[name]; set {
			t.Errorf("skill %s: the start sets it to %v", name, v)
		}
	}
	raw, _ := json.Marshal(s)
	for _, bad := range []string{"USER_SECRET", "user-token", "diary.md", "permissions", "notes@me", "user-model"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("the user's %s came along: %s", bad, raw)
		}
	}

	// The user's own profile reads that file itself.
	overrides, _ = startSettings(t, d, cwd, settings, filepath.Join(home, ".claude"))["skillOverrides"].(map[string]any)
	if len(overrides) != 5 || overrides["explicit"] != "on" || overrides["lark-doc"] != nil {
		t.Errorf("the user's own profile: %v", overrides)
	}
}

// Only a profile Persona created is private. On a machine whose plain claude starts in claude_start_dir, that profile is
// the user's own: a conversation there gets neither excludes
// nor switches, and the switches a private profile carries are the ones the user turned off there, not in a stale
// ~/.claude. A directory the user or a wrapper set up elsewhere stays as it is too; one an explicit pick puts below
// Persona's profile root is private.
func TestClaudeStartDirIsTheUserProfile(t *testing.T) {
	home := t.TempDir()
	d := setupProfiles(home)
	start := "~/.claude-main"
	d.start = &start
	cwd := filepath.Join(home, ".persona", "assistant")
	writeSettingsLayer(t, filepath.Join(home, ".claude", "settings.json"), `{"skillOverrides":{"stale":"off"}}`)
	writeSettingsLayer(t, filepath.Join(home, ".claude-main", "settings.json"), `{"skillOverrides":{"mine":"off"}}`)
	fixed := map[string]any{"design": "off", "doctor": "off", "plugin-authoring": "off", "ui-ux-pro-max": "off"}

	for _, profile := range []string{filepath.Join(home, ".claude-main"), filepath.Join(home, ".claude-work")} {
		if d.Private(profile) {
			t.Errorf("%s counts as private", profile)
		}
		s := startSettings(t, d, cwd, "", profile)
		if got := excludesOf(s); len(got) != 0 {
			t.Errorf("%s: excludes %v", profile, got)
		}
		if overrides, _ := s["skillOverrides"].(map[string]any); !maps.Equal(overrides, fixed) {
			t.Errorf("%s: skill switches %v, want %v", profile, overrides, fixed)
		}
	}

	for _, profile := range []string{filepath.Join(home, ".persona", "profiles", "claude"), filepath.Join(home, ".persona", "profiles", "other")} {
		s := startSettings(t, d, cwd, "", profile)
		if !slices.Contains(excludesOf(s), filepath.Join(home, ".claude", "CLAUDE.md")) {
			t.Errorf("%s: excludes %v", profile, excludesOf(s))
		}
		overrides, _ := s["skillOverrides"].(map[string]any)
		if overrides["mine"] != "off" || overrides["stale"] != nil {
			t.Errorf("%s: skill switches %v, want mine off and no stale", profile, overrides)
		}
	}
	// Persona's profile root itself is no conversation's profile.
	if d.Private(filepath.Join(home, ".persona", "profiles")) {
		t.Error("the profile root counts as private")
	}

	// With no claude_start_dir the user's switches come from the node's default.
	none := ""
	d.start = &none
	overrides, _ := startSettings(t, d, cwd, "", filepath.Join(home, ".persona", "profiles", "claude"))["skillOverrides"].(map[string]any)
	if overrides["stale"] != "off" || overrides["mine"] != nil {
		t.Errorf("no claude_start_dir: skill switches %v, want stale off and no mine", overrides)
	}
}
