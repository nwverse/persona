package kbtools

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

func TestResolveHandoffProjectForWorker(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, slug := range []string{"orchard", "todo-project", "secret-project"} {
		dirs := []string(nil)
		if slug == "orchard" {
			dirs = []string{"server:/code/orchard"}
		}
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "p", Dirs: dirs}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "secret-project", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, task, todo, leader, dir string
		want                          string
	}{
		{"leader inherited", "", "", "orchard", "", "orchard"},
		{"sensitive leader skipped", "", "", "secret-project", "", ""},
		{"todo project wins", "task-p", "todo-project", "orchard", "", "todo-project"},
		{"task project wins", "task-p", "", "orchard", "", "task-p"},
		{"directory match", "", "", "", "/code/orchard", "orchard"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveHandoffProject(ctx, h, tc.task, func() (string, string) {
				return tc.todo, tc.leader
			}, "server", tc.dir)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
