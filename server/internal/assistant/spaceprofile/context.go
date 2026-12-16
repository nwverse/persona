package spaceprofile

import (
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"strings"
)

// Domain is the declared memory boundary. The zero Domain is unspecified.
type Domain struct{ domain string }

// ParseDomain accepts only supported declarations and the legacy absence.
func ParseDomain(raw string) (out outcome.Of[Domain, Fail]) {
	switch raw {
	case "", "work", "life", "health", "general":
		return out.Ok(Domain{domain: raw})
	}
	return out.Err(invalidParts(wrong(nil, false, "spaceprofile.domain.invalid", "domain")))
}

// Wire returns the configured domain for adapters.
func (d Domain) Wire() string { return d.domain }

// ContextMode selects how much space context is carried. The zero value is compact.
type ContextMode struct{ contextMode string }

// ParseContextMode checks the context setting.
func ParseContextMode(raw string) (out outcome.Of[ContextMode, Fail]) {
	switch raw {
	case "", "track":
		return out.Ok(ContextMode{})
	case "engineering", "none":
		return out.Ok(ContextMode{contextMode: raw})
	}
	return out.Err(invalidParts(wrong(nil, false, "spaceprofile.context.invalid", "context")))
}

// Wire names the effective context mode for adapters.
func (m ContextMode) Wire() string {
	if m.contextMode == "" {
		return "track"
	}
	return m.contextMode
}

// SupervisionPolicy is the routing preference. The zero value disables patrols.
type SupervisionPolicy struct{ supervisionPolicy string }

// ParseSupervisionPolicy validates the background supervision setting.
func ParseSupervisionPolicy(raw string) (out outcome.Of[SupervisionPolicy, Fail]) {
	switch raw {
	case "", "none":
		return out.Ok(SupervisionPolicy{})
	case "leaders", "routine":
		return out.Ok(SupervisionPolicy{supervisionPolicy: raw})
	}
	return out.Err(invalidParts(wrong(nil, false, "spaceprofile.supervision.invalid", "supervision")))
}

// ResolveSupervision gives an appointed space lead precedence over background defaults.
func ResolveSupervision(p SupervisionPolicy, seat SupervisorID) SupervisionPolicy {
	if !seat.IsNone() {
		return SupervisionPolicy{supervisionPolicy: "space_lead"}
	}
	return p
}

// Wire names the effective supervision policy for adapters.
func (p SupervisionPolicy) Wire() string {
	if p.supervisionPolicy == "" {
		return "none"
	}
	return p.supervisionPolicy
}

// Project is a knowledge base slug. The zero Project is absent.
type Project struct{ project string }

// ParseProject checks a single project binding.
func ParseProject(raw string) (out outcome.Of[Project, Fail]) {
	if len(raw) > 128 || strings.TrimSpace(raw) == "" || !ParseSlug(raw).IsOk() {
		return out.Err(invalidParts(wrong(nil, false, "spaceprofile.project.invalid", "project")))
	}
	return out.Ok(Project{project: raw})
}

// Wire names a project for adapters.
func (p Project) Wire() string { return p.project }
