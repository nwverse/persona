package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PlanRoles reads one plan's collaboration roles for task_plan, so several tasks naming the same role read the
// catalog once. Make one with Component.PlanRoles for each plan.
type PlanRoles struct {
	c       *Component
	rolesOn func(context.Context) bool
	roles   map[string]planRole
}

// planRole is one cached role lookup (RolePolicy).
type planRole struct {
	name  string
	tier  ModelTier
	found bool
}

// PlanRoles starts one plan's role reads. rolesOn is the caller's collaboration-roles switch, read only for a task
// that names no role.
func (c *Component) PlanRoles(rolesOn func(context.Context) bool) *PlanRoles {
	return &PlanRoles{c: c, rolesOn: rolesOn, roles: map[string]planRole{}}
}

// LockReadonly applies a read-only collaboration role's contract while the plan is made, for a task naming tier
// (trimmed; "" is the default role): a task that names a write capability or permission mode is refused before a card
// exists, and one that names neither is to be locked to the read-only capability (true). The same contract is
// enforced again at the start (resolveLaunch), so a catalog change between the card and Start cannot widen it. A
// catalog read failure here is not made a plan failure: the start's resolution reports it.
func (p *PlanRoles) LockReadonly(ctx context.Context, tier, capability, permission string, readonly bool) (bool, error) {
	if tier == "" && !p.rolesOn(ctx) {
		return false, nil
	}
	role, cached := p.roles[tier]
	if !cached {
		name, roleTier, found, err := p.c.RolePolicy(ctx, tier)
		if err != nil {
			return false, nil
		}
		role = planRole{name: name, tier: roleTier, found: found}
		p.roles[tier] = role
	}
	if !role.found || !role.tier.Readonly {
		return false, nil
	}
	if !readonly {
		if request := WriteIntent(capability, permission, ""); request != "" {
			return false, i18n.Err("assistant-model_profiles.err_role_readonly_write", i18n.Args{
				"tier": i18n.Verbatim(role.name), "request": i18n.Verbatim(request),
			})
		}
	}
	return true, nil
}

// RoleReadonly is whether the role a dispatch naming handle would use is read-only (RolePolicy); false when the
// catalog cannot be read.
func (c *Component) RoleReadonly(ctx context.Context, handle string) bool {
	_, tier, found, err := c.RolePolicy(ctx, handle)
	return err == nil && found && tier.Readonly
}
