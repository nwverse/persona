package spaceprofileadapt

import (
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"slices"
)

// Context resolves a track's effective policy after kind and per-space overrides.
// Named spaces default to work isolation. Main preserves the unscoped reader.
func Context(r Record, seat string) (Record, error) {
	if r.Domain == "" {
		switch r.Slug {
		case "":
		case "life", "health":
			r.Domain = r.Slug
		default:
			r.Domain = "work"
		}
	}
	domain, df := outcome.Unpack(spaceprofile.ParseDomain(r.Domain))
	mode, mf := outcome.Unpack(spaceprofile.ParseContextMode(r.ContextMode))
	policy, pf := outcome.Unpack(spaceprofile.ParseSupervisionPolicy(r.SupervisionPolicy))
	supervisor, sf := outcome.Unpack(spaceprofile.ParseSupervisorID(seat))
	if df != nil || mf != nil || pf != nil || sf != nil {
		return Record{}, errors.New("invalid space context configuration")
	}
	r.Domain, r.ContextMode, r.SupervisionPolicy = domain.Wire(), mode.Wire(), spaceprofile.ResolveSupervision(policy, supervisor).Wire()
	var projects []string
	for _, raw := range r.Projects {
		project, f := outcome.Unpack(spaceprofile.ParseProject(raw))
		if f != nil {
			return Record{}, errors.New("projects: expected project slugs")
		}
		if !slices.Contains(projects, project.Wire()) {
			projects = append(projects, project.Wire())
		}
	}
	r.Projects = projects
	return r, nil
}
