package claude

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
)

func autoModeOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Make auto mode your default permission mode?\n\n" +
		" Auto mode lets Claude decide which actions are safe to run without asking.\n\n" +
		strings.Join(choices, "\n") + "\n\n" +
		" Enter to confirm · Esc to cancel\n"
}

func externalImportsOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Allow external CLAUDE.md file imports?\n\n" +
		strings.Join(choices, "\n") + "\n\n Enter to confirm · Esc to cancel\n"
}

func autoCompactNotice(options string) string {
	return "────────────────────────────────────────────────────────────────────────────────\n" +
		"  Autocompact now defaults to 400k tokens\n\n" +
		"  Auto will now compact near 400k tokens instead of 1M.\n" +
		"  You can change your model's compaction threshold at any time with\n" +
		"  /autocompact.\n\n" + options + "\n\n" +
		"  Enter to confirm · Esc to close\n"
}

const autoCompactNoticeOptions = "  ❯ Apply (all models)\n    Apply (Opus 5.5 only)\n    Keep 1M"

// dialogName is d's name for a test's message, "none" for nil.
func dialogName(d *startDialog) string {
	if d == nil {
		return "none"
	}
	return d.Name
}

// The offer to make auto mode the default is declined by what its choices say, wherever the cursor and the declining
// choice are; with no such choice it is dismissed with Esc. It never changes the user's setting.
func TestAutoModeDefaultIsDeclined(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
		want   []string
	}{
		{"numbered, cursor on Yes", autoModeOffer(" ❯ 1. Yes, make auto mode my default", "   2. No, keep current mode"),
			[]string{"down", "enter"}},
		{"numbered, cursor on No", autoModeOffer("   1. Yes, make auto mode my default", " ❯ 2. No, keep current mode"),
			[]string{"enter"}},
		{"numbered, no cursor drawn", autoModeOffer("   1. Yes", "   2. No"), []string{"down", "enter"}},
		{"unnumbered Yes/No", autoModeOffer("  ❯ Yes", "    No"), []string{"down", "enter"}},
		{"three choices, Not now", autoModeOffer(" ❯ 1. Yes, use auto mode by default", "   2. Not now", "   3. Never ask again"),
			[]string{"down", "enter"}},
		{"keep first", autoModeOffer(" ❯ 1. Keep my current default", "   2. Switch to auto mode"), []string{"enter"}},
		{"declining choice last, cursor below it", autoModeOffer("   1. Yes", "   2. Maybe later", " ❯ 3. Learn more"),
			[]string{"up", "enter"}},
		{"no declining choice", autoModeOffer(" ❯ 1. Yes, make it my default", "   2. Learn more"), []string{"esc"}},
		{"unread choices", strings.ReplaceAll(autoModeOffer("  [Yes]   [No]"), "Enter to confirm · Esc to cancel", ""),
			[]string{"esc"}},
		{"wrapped in a frame, other case", "╭────────────────────────────╮\n│ Make Auto Mode your       │\n│ Default Permission Mode? │\n" +
			"│                           │\n│ ❯ 1. Yes                  │\n│   2. No                   │\n╰────────────────────────────╯\n" +
			" Enter to confirm · Esc to cancel\n", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, keys := matchStartDialog(claudeStartDialogs, tc.screen, inputwire.DialogPolicy{})
			if d == nil || d.Name != startDialogAutoMode || d.ChangesUserSettings || !slices.Equal(keys, tc.want) {
				t.Fatalf("got %s %v, want %v", dialogName(d), keys, tc.want)
			}
		})
	}
}

// Only the offer is answered: claude's input box with the words in a banner, other screens and other dialogs are not.
func TestAutoModeDefaultLeavesOtherScreens(t *testing.T) {
	banner := "auto mode can now be your default permission mode: see /config\n" + screenFixture(t, "claude-2.1.312-empty-162.txt")
	for name, s := range map[string]string{
		"banner over the input box": banner,
		"empty input box":           screenFixture(t, "claude-2.1.312-empty-162.txt"),
		"model picker":              screenFixture(t, "claude-2.1.312-model-picker-162.txt"),
		"auto mode on footer":       "> \n  ⏵⏵ auto mode on (shift+tab to cycle)",
	} {
		if keys := autoModeDefaultKeys(s); keys != nil {
			t.Errorf("%s: %v", name, keys)
		}
	}
}

// The table keeps the answers the matchers gave before it: trust first, then the first-run screens, the Bypass
// Permissions confirmation only for a start that asked for bypass.
func TestClaudeStartDialogsKeepTheirAnswers(t *testing.T) {
	trust := screenFixture(t, "claude-2.1.312-trust-162.txt")
	if d, keys := matchStartDialog(claudeStartDialogs, trust, inputwire.DialogPolicy{}); d == nil || !d.Started || !slices.Equal(keys, TrustKeys(trust)) {
		t.Errorf("trust: %s %v", dialogName(d), keys)
	}
	notes := "Security notes:\n 1. Claude can make mistakes\n\nPress Enter to continue…"
	if d, keys := matchStartDialog(claudeStartDialogs, notes, inputwire.DialogPolicy{}); d == nil || d.Started || !slices.Equal(keys, []string{"enter"}) {
		t.Errorf("security notes: %s %v", dialogName(d), keys)
	}
	if d, _ := matchStartDialog(claudeStartDialogs, bypassConfirm(t), inputwire.DialogPolicy{}); d != nil {
		t.Errorf("bypass confirmation answered on a start that did not ask for bypass: %v", d.Name)
	}
	bypass := inputwire.DialogPolicy{AcceptBypass: true}
	if d, keys := matchStartDialog(claudeStartDialogs, bypassConfirm(t), bypass); d == nil || d.Name != DialogBypass ||
		!slices.Equal(keys, []string{"down", "enter"}) {
		t.Errorf("bypass: %s %v", dialogName(d), keys)
	}
	if d, _ := matchStartDialog(claudeStartDialogs, screenFixture(t, "claude-2.1.312-empty-162.txt"), bypass); d != nil {
		t.Errorf("input box answered as %s", d.Name)
	}
}

// TestClaudeRepositoryTrustDialogWiring pins the startup table wiring for the 2026-12 "Trust this
// repository?" prompt; the full key/cursor matrix and fail-closed frames live in agentexec/claude/trust_test.go.
func TestClaudeRepositoryTrustDialogWiring(t *testing.T) {
	policy := inputwire.DialogPolicy{}
	// Real capture shape: cursor opens on the first row "No, exit"; the grant is the second row.
	s := "Trust this repository?\n/home/alice/work/my-repo\nOpened from /home/alice/work/parent\n\n" +
		"Files here can run code without asking.\n\n❯ No, exit\n  Yes, I trust this repository\nenter to confirm · esc to cancel"
	d, keys := matchStartDialog(claudeStartDialogs, s, policy)
	if d == nil || d.Name != "claude_folder_trust" || !d.Started || !d.ChangesUserSettings ||
		!slices.Equal(keys, []string{"down", "enter"}) {
		t.Fatalf("match = %s keys %v, want claude_folder_trust [down enter]", dialogName(d), keys)
	}
	if !knownStartDialog(claudeStartDialogs, s, policy) || UnknownStartDialog(s, policy) != nil {
		t.Fatal("repository trust prompt must be known and not reported unrecognized")
	}
	// Question only: no keys yet (fail closed) but still a known dialog, never an unrecognized one.
	forming := "Trust this repository?\n/home/alice/work/my-repo\n"
	if d, keys := matchStartDialog(claudeStartDialogs, forming, policy); d != nil || keys != nil ||
		!knownStartDialog(claudeStartDialogs, forming, policy) || UnknownStartDialog(forming, policy) != nil {
		t.Fatal("forming repository prompt must wait for the next frame as a known dialog")
	}
}

// An unrecognized dialog is a list of choices with claude's input box not drawn that none of the table's rows is:
// never claude's input box, its loading screen, nor a known dialog (answerable yet or not).
func TestUnknownStartDialog(t *testing.T) {
	if d := UnknownStartDialog(screenFixture(t, "claude-2.1.312-model-picker-162.txt"), inputwire.DialogPolicy{}); d == nil || len(d.Options) != 6 {
		t.Errorf("model picker: %+v", d)
	}
	for name, s := range map[string]string{
		"input box":          screenFixture(t, "claude-2.1.312-empty-162.txt"),
		"loading":            "Claude Code\n loading…",
		"trust":              screenFixture(t, "claude-2.1.312-trust-162.txt"),
		"bypass":             bypassConfirm(t),
		"auto mode":          autoModeOffer(" ❯ 1. Yes", "   2. No"),
		"theme, no cursor":   "Choose the text style that looks best with your terminal\n  Auto (match terminal)\n  Dark mode",
		"shell":              "~/proj % ",
		"agent list in chat": "⏺ I will:\n  1. read\n  2. fix\n\n> \n  ? for shortcuts",
	} {
		if d := UnknownStartDialog(s, inputwire.DialogPolicy{}); d != nil {
			t.Errorf("%s: read as unrecognized: %+v", name, d)
		}
	}
}

func TestExternalImportsStartDialog(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		want         []string
	}{
		{"numbered, cursor on Yes", externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. No, continue without external imports"),
			[]string{"down", "enter"}},
		{"numbered, cursor on No", externalImportsOffer("   1. Yes, allow external imports", " ❯ 2. No, continue without external imports"),
			[]string{"enter"}},
		{"numbered, no cursor drawn", externalImportsOffer("   1. Yes", "   2. No"), []string{"down", "enter"}},
		{"unnumbered, cursor on Yes", externalImportsOffer(" ❯ Yes", "   No"), []string{"down", "enter"}},
		{"unnumbered, cursor on No", externalImportsOffer("   Yes", " ❯ No"), []string{"enter"}},
		{"no declining option", externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. Learn more"), []string{"esc"}},
		{"no parsed options", externalImportsOffer(" [Yes] [No]"), []string{"esc"}},
		{"wrapped in a box", "╭─────────────────────╮\n│ Allow               │\n│ EXTERNAL CLAUDE.md  │\n│ file imports?      │\n" +
			"│ ❯ 1. Yes            │\n│   2. No             │\n╰─────────────────────╯", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scoped := inputwire.DialogPolicy{DeclineExternalImports: true}
			d, keys := matchStartDialog(claudeStartDialogs, tc.screen, scoped)
			if d == nil || d.Name != startDialogExternalImports || !d.Started ||
				d.ChangesUserSettings || !slices.Equal(keys, tc.want) {
				t.Fatalf("worktree dialog = %s, keys = %v, want %v", dialogName(d), keys, tc.want)
			}
			if d := UnknownStartDialog(tc.screen, scoped); d != nil {
				t.Errorf("worktree dialog reported as unknown: %+v", d)
			}
			ordinary := inputwire.DialogPolicy{AcceptBypass: true}
			if d, keys := matchStartDialog(claudeStartDialogs, tc.screen, ordinary); d != nil || keys != nil {
				t.Errorf("ordinary dialog = %s, keys = %v", dialogName(d), keys)
			}
			if d := UnknownStartDialog(tc.screen, ordinary); d == nil {
				t.Error("ordinary dialog was not reported as unknown")
			}
		})
	}
}

func TestExternalImportsBannerLeavesInputBoxAlone(t *testing.T) {
	s := "Allow external CLAUDE.md file imports?\n" + screenFixture(t, "claude-2.1.312-empty-162.txt")
	if d, keys := matchStartDialog(claudeStartDialogs, s, inputwire.DialogPolicy{DeclineExternalImports: true}); d != nil || len(keys) != 0 {
		t.Errorf("input box treated as %s with keys %v", dialogName(d), keys)
	}
}

func TestAutoCompactOfferKeepsExistingSetting(t *testing.T) {
	for _, tc := range []struct {
		name, options string
		want          []string
	}{
		{"unnumbered", autoCompactNoticeOptions, []string{"down", "down", "enter"}},
		{"numbered", "  ❯ 1. Apply (all models)\n    2. Keep 1M", []string{"down", "enter"}},
		{"cursor on Keep", "    Apply (all models)\n  ❯ Keep 1M", []string{"enter"}},
		{"missing cursor", "    1. Apply (all models)\n    2. Keep 1M", []string{"esc"}},
		{"missing Keep", "  ❯ Apply (all models)\n    Apply (Opus 5.5 only)", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, got := matchStartDialog(claudeStartDialogs, autoCompactNotice(tc.options), inputwire.DialogPolicy{})
			if d == nil || d.Name != startDialogAutoCompact || d.ChangesUserSettings || !slices.Equal(got, tc.want) {
				t.Fatalf("dialog %s, keys %v, want %v", dialogName(d), got, tc.want)
			}
		})
	}
}

func TestAutoCompactOfferLeavesActiveInputAlone(t *testing.T) {
	screen := autoCompactNotice(autoCompactNoticeOptions) + screenFixture(t, "claude-2.1.312-empty-162.txt")
	if keys := autoCompactOfferKeys(screen); keys != nil {
		t.Fatalf("active input gets unexpected keys: %v", keys)
	}
}

func bypassConfirm(t *testing.T) string {
	return screenFixture(t, "claude-2.1.322-bypass-confirm-160.txt")
}
