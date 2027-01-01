package runtimeextras

import (
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/titlelang"
	"github.com/nwverse/persona/server/internal/proto"
)

func strPtr(s string) *string { return &s }

func TestExplicitRuntimeTitleAndStartParams(t *testing.T) {
	cases := []struct {
		name        string
		title       *string
		tab         *string
		placeholder *bool
		want        string
	}{
		{name: "nil title", tab: strPtr("persona"), want: ""},
		{name: "blank title", title: strPtr("   \t "), tab: strPtr("persona"), want: ""},
		{name: "explicit CJK title with persona tab (new manager)", title: strPtr("  修复标题不同步  "), tab: strPtr("persona"), placeholder: boolPtr(false), want: "修复标题不同步"},
		{name: "explicit CJK title with persona tab (legacy omission)", title: strPtr("  修复标题不同步  "), tab: strPtr("persona"), want: "修复标题不同步"},
		{name: "explicit ASCII slug matching tab with placeholder=false preserved", title: strPtr("fix-login"), tab: strPtr("fix-login"), placeholder: boolPtr(false), want: "fix-login"},
		{name: "explicit persona title matching tab with placeholder=false preserved", title: strPtr("persona"), tab: strPtr("persona"), placeholder: boolPtr(false), want: "persona"},
		{name: "explicit placeholder=true drops any title", title: strPtr("修复标题不同步"), tab: strPtr("persona"), placeholder: boolPtr(true), want: ""},
		{name: "explicit placeholder=true drops ASCII slug", title: strPtr("run-the-tests"), tab: strPtr("run-the-tests"), placeholder: boolPtr(true), want: ""},

		// N-1 rolling upgrade (old hub/manager + new node): title_placeholder omitted (nil).
		{name: "legacy default tab placeholder persona", title: strPtr("persona"), tab: strPtr("persona"), want: ""},
		{name: "legacy default tab placeholder persona-2", title: strPtr("persona-2"), tab: strPtr("persona-2"), want: ""},
		{name: "legacy default tab placeholder agent-1", title: strPtr("agent-1"), tab: strPtr("agent-1"), want: ""},
		{name: "legacy default tab placeholder numeric", title: strPtr("12"), tab: strPtr("12"), want: ""},
		{name: "legacy localTabName ASCII slug dropped", title: strPtr("fix-login"), tab: strPtr("fix-login"), want: ""},
		{name: "legacy localTabName multi-word slug dropped", title: strPtr("fix-pr-13875"), tab: strPtr("fix-pr-13875"), want: ""},
		{name: "legacy localTabName single 3+ letter word slug dropped", title: strPtr("refactor"), tab: strPtr("refactor"), want: ""},
		{name: "legacy localTabName 24-char truncated slug dropped", title: strPtr("a-very-long-name-that-ke"), tab: strPtr("a-very-long-name-that-ke"), want: ""},
		{name: "legacy localTabName padded whitespace still dropped", title: strPtr(" fix-login "), tab: strPtr("fix-login"), want: ""},

		// Non-placeholder shapes when title_placeholder is omitted (nil): keep explicit title.
		{name: "legacy omission keeps slug when tab differs", title: strPtr("fix-login"), tab: strPtr("other-tab"), want: "fix-login"},
		{name: "legacy omission keeps slug when tab is nil", title: strPtr("fix-login"), tab: nil, want: "fix-login"},
		{name: "legacy omission keeps persona when tab differs", title: strPtr("persona"), tab: strPtr("other"), want: "persona"},
		{name: "legacy omission keeps mixed-case title even when tab matches", title: strPtr("Fix Login"), tab: strPtr("Fix Login"), want: "Fix Login"},
		{name: "legacy omission keeps uppercase ASCII even when tab matches", title: strPtr("Fix-Login"), tab: strPtr("Fix-Login"), want: "Fix-Login"},
		{name: "legacy omission keeps spaces even when tab matches", title: strPtr("fix login"), tab: strPtr("fix login"), want: "fix login"},
		{name: "legacy omission keeps slug longer than 24 chars", title: strPtr("a-very-long-name-that-kee"), tab: strPtr("a-very-long-name-that-kee"), want: "a-very-long-name-that-kee"},
		{name: "legacy omission keeps 2-letter tokens with no 3-letter word", title: strPtr("pr-12-qa"), tab: strPtr("pr-12-qa"), want: "pr-12-qa"},
		{name: "legacy omission keeps letters-joined-to-digits token with no 3-letter word", title: strPtr("pr123-v2"), tab: strPtr("pr123-v2"), want: "pr123-v2"},
		{name: "legacy omission keeps underscore name", title: strPtr("fix_login"), tab: strPtr("fix_login"), want: "fix_login"},
		{name: "legacy omission keeps double hyphen name", title: strPtr("fix--login"), tab: strPtr("fix--login"), want: "fix--login"},
		{name: "legacy omission keeps CJK title matching tab", title: strPtr("修复登录超时"), tab: strPtr("修复登录超时"), want: "修复登录超时"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExplicitRuntimeTitle(tc.title, tc.tab, tc.placeholder); got != tc.want {
				t.Fatalf("ExplicitRuntimeTitle(%v, %v, %v) = %q, want %q", tc.title, tc.tab, tc.placeholder, got, tc.want)
			}
		})
	}

	if got := DerefString(nil); got != "" {
		t.Fatalf("DerefString(nil) = %q, want empty", got)
	}
	if got := DerefString(strPtr("tab-1")); got != "tab-1" {
		t.Fatalf("DerefString(tab-1) = %q, want tab-1", got)
	}

	imgs := []proto.Image{{Mime: "image/png", Data: "AAAA"}}
	withTitle := BuildRuntimeStartParams("/repo", "fix bug", "claude", "opus", "default", "high", "修复标题不同步", "ws-1", "", "sid-1", "claude", "msg-1", imgs, false, false, false, true)
	if withTitle["title"] != "修复标题不同步" {
		t.Fatalf("BuildRuntimeStartParams title = %v, want 修复标题不同步", withTitle["title"])
	}
	if withTitle["enforce_readonly"] != true {
		t.Fatalf("BuildRuntimeStartParams enforce_readonly = %v, want true", withTitle["enforce_readonly"])
	}
	if !reflect.DeepEqual(withTitle["images"], imgs) {
		t.Fatalf("BuildRuntimeStartParams images = %v, want %v", withTitle["images"], imgs)
	}

	withoutTitle := BuildRuntimeStartParams("/repo", "fix bug", "", "", "", "", "", "", "", "", "", "", nil, false, false, false, false)
	if _, ok := withoutTitle["title"]; ok {
		t.Fatalf("BuildRuntimeStartParams included empty title: %v", withoutTitle)
	}
}

// TestExplicitRuntimeTitleDropsEveryLegacyLocalTabNameRapid proves via property testing that every possible
// titlelang.LocalTabName(prompt) sent as both title and tab_name by an N-1 manager (title_placeholder omitted) is
// stripped by ExplicitRuntimeTitle, while an explicit title_placeholder=false from a new manager always preserves any
// non-blank title.
func TestExplicitRuntimeTitleDropsEveryLegacyLocalTabNameRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prompt := rapid.String().Draw(t, "prompt")
		slug := titlelang.LocalTabName(prompt)
		if got := ExplicitRuntimeTitle(strPtr(slug), strPtr(slug), nil); got != "" {
			t.Fatalf("N-1 LocalTabName(%q) = %q was forwarded as explicit title %q", prompt, slug, got)
		}
		if got := ExplicitRuntimeTitle(strPtr(slug), strPtr(slug), boolPtr(true)); got != "" {
			t.Fatalf("title_placeholder=true for %q was forwarded as %q", slug, got)
		}
		if trimmed := strings.TrimSpace(slug); trimmed != "" {
			if got := ExplicitRuntimeTitle(strPtr(slug), strPtr(slug), boolPtr(false)); got != trimmed {
				t.Fatalf("title_placeholder=false for %q = %q, want %q", slug, got, trimmed)
			}
		}
	})
}

// TestExplicitRuntimeTitlePreservesExplicitTitlesRapid verifies that any non-blank title paired with
// title_placeholder=false is preserved verbatim after trimming, and any title paired with title_placeholder=true is
// dropped regardless of tab_name.
func TestExplicitRuntimeTitlePreservesExplicitTitlesRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		title := rapid.String().Draw(t, "title")
		tab := rapid.String().Draw(t, "tab")
		want := strings.TrimSpace(title)
		if got := ExplicitRuntimeTitle(strPtr(title), strPtr(tab), boolPtr(false)); got != want {
			t.Fatalf("placeholder=false ExplicitRuntimeTitle(%q, %q) = %q, want %q", title, tab, got, want)
		}
		if got := ExplicitRuntimeTitle(strPtr(title), strPtr(tab), boolPtr(true)); got != "" {
			t.Fatalf("placeholder=true ExplicitRuntimeTitle(%q, %q) = %q, want empty", title, tab, got)
		}
	})
}
