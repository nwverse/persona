//go:build unix

package rulebooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLocalMainRulesOnlyReadsPrivateBoundedMarkdown(t *testing.T) {
	const rule = "- Run the named tests."
	const heading = "- Local working rules from the owner. Follow them in this conversation.\n  "
	for _, tc := range []struct {
		name, body, want string
		mode             os.FileMode
	}{
		{name: "absent"},
		{name: "read only", body: rule + "\n", mode: 0o400, want: heading + rule},
		{name: "other readers", body: rule, mode: 0o640},
		{name: "empty", body: " \n", mode: 0o600},
		{name: "invalid UTF-8", body: "\xff", mode: 0o600},
		{name: "binary", body: rule + "\x00", mode: 0o600},
		{name: "raw byte limit", body: rule + strings.Repeat(" ", mainRulebooksMaxBytes), mode: 0o600},
		{name: "rendered byte limit", body: strings.Repeat("x", mainRulebooksMaxBytes), mode: 0o600},
		{name: "private profile", body: rule + "\n[用户原话] A private note.", mode: 0o600}, // i18n-ignore: profile marker
		{name: "sensitive text", body: rule + "\nSee the medical diagnosis.", mode: 0o600},
		{name: "credential marker", body: rule + "\n-----BEGIN PRIVATE KEY-----", mode: 0o600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.mode != 0 {
				if err := os.WriteFile(filepath.Join(dir, localMainRulesFile), []byte(tc.body), tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			c := New(mainHost{}).WithLocalMainRules(filepath.Join(dir, "manager.json"))
			if got := c.localMainRules(); got != tc.want {
				t.Fatalf("rendered %d bytes, want %d bytes", len(got), len(tc.want))
			}
		})
	}
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "other.md")
	if err := os.WriteFile(target, []byte(rule), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, localMainRulesFile)); err != nil {
		t.Fatal(err)
	}
	if got := New(mainHost{}).WithLocalMainRules(filepath.Join(dir, "manager.json")).localMainRules(); got != "" {
		t.Fatal("read a linked file")
	}
}

func TestMainSectionFitsLocalAndLedgerRulesTogether(t *testing.T) {
	dir := t.TempDir()
	local := strings.Repeat("x", mainRulebooksMaxBytes-512)
	if err := os.WriteFile(filepath.Join(dir, localMainRulesFile), []byte(local), 0o400); err != nil {
		t.Fatal(err)
	}
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: "en"})
	books := []assistantwire.RulebookConfig{{Slug: "general", Title: "General", Audience: assistantwire.RulebookAudience{Roles: []string{"main"}, InjectSnapshot: true}}}
	rules := map[string][]proto.AssistantEntry{"general": {
		mainSectionRule("general", "first", 95, "Keep this ledger rule."),
		mainSectionRule("general", "second", 10, strings.Repeat("y", 500)),
	}}
	base.SetStore(leaderStore{MemStore: &platformtest.MemStore{}, kept: &leaderKept{}, rules: rules})
	c := New(mainHost{fakeHost{FakeBase: base, installed: true, rulebooks: books}}).WithLocalMainRules(filepath.Join(dir, "manager.json"))
	dedup := memrecall.NewTurnDedup()
	section := c.MainSection(t.Context(), "own-box", "main-1", dedup, func(context.Context, string, string) bool { return true }, strings.ToLower)
	if !strings.HasPrefix(section, prompts.RenderLocalMainRules(local)+"\n") || len(section) > mainRulebooksMaxBytes ||
		!strings.Contains(section, "Keep this ledger rule.") || !strings.Contains(section, "1 lower-priority rules left out") ||
		!dedup.Has("first", "") || dedup.Has("second", "") {
		t.Fatalf("local and ledger rules did not share the %d-byte budget (got %d bytes)", mainRulebooksMaxBytes, len(section))
	}
}

func TestMainWorkingTextScope(t *testing.T) {
	dir := t.TempDir()
	const rule = "Check backup records before rolling back."
	if err := os.WriteFile(filepath.Join(dir, localMainRulesFile), []byte(rule), 0600); err != nil {
		t.Fatal(err)
	}
	c := New(mainHost{}).WithLocalMainRules(filepath.Join(dir, "manager.json"))
	owner := func(_ context.Context, machine, session string) bool { return machine == "home" && session == "main-1" }
	for _, tc := range []struct{ machine, session, want string }{{"home", "main-1", rule}, {"home", "guest", ""}, {"other", "main-1", ""}, {"", "main-1", ""}} {
		if got := c.MainWorkingText(t.Context(), tc.machine, tc.session, owner); got != tc.want {
			t.Error("owner session check failed")
		}
	}
}
