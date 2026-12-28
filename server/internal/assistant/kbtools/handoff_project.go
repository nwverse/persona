package kbtools

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

// ResolveHandoffProject chooses the worker retrieval coordinate: the live
// todo project, the task field, a unique directory match, then the leader's
// bound project. facts reads the root-owned todo and leader state; the
// inherited slug must pass the live, non-sensitive worker gate.
func ResolveHandoffProject(ctx context.Context, host Host, taskProject string, facts func() (todoProject, leaderSlug string), machine, dir string) string {
	explicit := strings.TrimSpace(taskProject)
	var leaderSlug string
	if facts != nil {
		saved, bound := facts()
		if saved = strings.TrimSpace(saved); saved != "" {
			explicit = saved
		} else {
			leaderSlug = bound
		}
	}
	e, err := host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil {
		return ""
	}
	var slugs []string
	if dir = strings.TrimSpace(dir); machine != "" && dir != "" {
		for _, p := range e.ProjectsForDir(machine, dir) {
			if p != nil {
				slugs = append(slugs, p.Slug)
			}
		}
	}
	return memoryapp.ResolveHandoffProject(explicit, memoryapp.UniqueProjectSlug(slugs), leaderSlug, func(slug string) bool {
		return WorkerProjectAllowed(e, slug)
	})
}
