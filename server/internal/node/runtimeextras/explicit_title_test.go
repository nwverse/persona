package runtimeextras

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func strPtr(s string) *string { return &s }

func TestExplicitRuntimeTitleAndStartParams(t *testing.T) {
	cases := []struct {
		name        string
		title       *string
		tab         *string
		placeholder bool
		want        string
	}{
		{name: "nil title", tab: strPtr("persona"), want: ""},
		{name: "blank title", title: strPtr("   \t "), tab: strPtr("persona"), want: ""},
		{name: "explicit CJK title with persona tab", title: strPtr("  修复标题不同步  "), tab: strPtr("persona"), want: "修复标题不同步"},
		{name: "explicit short ASCII title matching tab", title: strPtr("fix-login"), tab: strPtr("fix-login"), want: "fix-login"},
		{name: "explicit placeholder flag drops title", title: strPtr("run-the-tests"), tab: strPtr("run-the-tests"), placeholder: true, want: ""},
		{name: "legacy default tab placeholder persona", title: strPtr("persona"), tab: strPtr("persona"), want: ""},
		{name: "legacy default tab placeholder persona-2", title: strPtr("persona-2"), tab: strPtr("persona-2"), want: ""},
		{name: "legacy default tab placeholder agent-1", title: strPtr("agent-1"), tab: strPtr("agent-1"), want: ""},
		{name: "legacy default tab placeholder numeric", title: strPtr("12"), tab: strPtr("12"), want: ""},
		{name: "persona title kept when tab differs", title: strPtr("persona"), tab: strPtr("other"), want: "persona"},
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
