package httpauth

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (p principal) Restricted() bool {
	return p.Role == RoleExtension || p.Role == RoleScoped || p.Role == RoleReadOnly
}

func (p principal) IsExtension() bool { return p.Role == RoleExtension }
func (p principal) Scoped() bool      { return p.Role == RoleScoped }
func (p principal) OwnerTrust(verdict extwire.OwnerVerdict, capabilities []string, legacy func() []string) bool {
	if !p.IsExtension() {
		return false
	}
	if verdict != extwire.OwnerUnreported {
		return verdict == extwire.OwnerConfirmed
	}
	if slices.Contains(capabilities, assistantwire.CapabilityExtensionInfoAccessScoped) {
		return false
	}
	return slices.Contains(legacy(), p.Extension)
}

type SessionAccess = sessionAccess
type sessionAccess struct {
	Principal func(*http.Request) Principal
	Owner     func(*http.Request) bool
}

func (h sessionAccess) Restricted(r *http.Request) bool { return h.Principal(r).Restricted() }
func (h sessionAccess) HideSpaces(r *http.Request) bool {
	return h.Principal(r).Restricted() && !h.Owner(r)
}

func (h sessionAccess) NeedsToldView(r *http.Request) bool {
	return h.Principal(r).IsExtension() && !h.Owner(r)
}

func (h sessionAccess) FilterCards(r *http.Request, cards []proto.Interaction, hidden func(proto.Interaction) bool) []proto.Interaction {
	p := h.Principal(r)
	if !p.Restricted() {
		return cards
	}
	em := p.ExtensionManager()
	return slices.DeleteFunc(cards, func(ix proto.Interaction) bool {
		return em != "" && cmp.Or(ix.Manager, assistantwire.AssistantID) != em || ix.Private || (p.Role == RoleReadOnly && ix.ToolName == proto.SecretHandoffTool) || h.HideSpaces(r) && hidden(ix)
	})
}

func (p principal) Full() bool    { return p.Role == RoleFull }
func (p principal) MayLink() bool { return p.Full() || p.IsExtension() }
func (p principal) ModeRestricted() bool {
	return p.Scoped() && !slices.Contains(p.Scopes, extwire.ScopeAgentsPermissionMode)
}

func (p principal) ExternalRole() assistantwire.AgentExternalOriginRole {
	if p.IsExtension() {
		return assistantwire.AgentExternalRoleExtension
	}
	if p.Scoped() {
		return assistantwire.AgentExternalRoleScoped
	}
	return ""
}

func (p principal) AnswerOnly() bool { return p.Role == RoleAnswer }
func (p principal) ReadOnly() bool   { return p.Role == RoleReadOnly }
