//go:build !windows

package planstarttest_test

import (
	"testing"
)

// Through the node's session.start RPC, an explicit title reaches a connected runtime in params["title"], while
// placeholder titles (marked title_placeholder=true, or legacy N-1 default/ASCII-slug tab names sent without
// title_placeholder when title == tab_name) are stripped before the runtime receives session.start.
func TestRuntimeSessionStartForwardsExplicitTitleAndDropsPlaceholders(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	rt := connectRORuntime(t, h, "t3ext", "claude", "t3-claude", roCaps(true, true, true, false, true))

	cases := []struct {
		name      string
		params    map[string]any
		wantTitle string
	}{
		{
			name: "explicit CJK title with persona tab",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Fix the bug",
				"tab_name": "persona", "title": "修复标题不同步", "title_placeholder": false,
			},
			wantTitle: "修复标题不同步",
		},
		{
			name: "new manager explicit short ASCII slug matching tab preserved via title_placeholder=false",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Investigate login",
				"tab_name": "fix-login", "title": "fix-login", "title_placeholder": false,
			},
			wantTitle: "fix-login",
		},
		{
			name: "new manager title_placeholder=true strips placeholder title",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Run the tests",
				"tab_name": "run-the-tests", "title": "run-the-tests", "title_placeholder": true,
			},
			wantTitle: "",
		},
		{
			name: "old manager legacy default persona placeholder stripped",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Check release notes",
				"tab_name": "persona", "title": "persona",
			},
			wantTitle: "",
		},
		{
			name: "old manager legacy ASCII localTabName slug stripped when title_placeholder omitted",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Fix login",
				"tab_name": "fix-login", "title": "fix-login",
			},
			wantTitle: "",
		},
		{
			name: "old manager explicit human title preserved when title_placeholder omitted",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Investigate login",
				"tab_name": "Fix login timeout", "title": "Fix login timeout",
			},
			wantTitle: "Fix login timeout",
		},
		{
			name: "old manager explicit ASCII slug preserved when tab_name differs",
			params: map[string]any{
				"cwd": h.cwd, "launcher": "t3-claude", "prompt": "Investigate login",
				"tab_name": "persona", "title": "fix-login",
			},
			wantTitle: "fix-login",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.call("session.start", tc.params); err != nil {
				t.Fatalf("session.start: %v", err)
			}
			got, has := rt.lastStart()["title"]
			if tc.wantTitle == "" {
				if has {
					t.Fatalf("runtime received unexpected title %q in %v", got, rt.lastStart())
				}
				return
			}
			if got != tc.wantTitle {
				t.Fatalf("runtime title = %q, want %q", got, tc.wantTitle)
			}
		})
	}
}
