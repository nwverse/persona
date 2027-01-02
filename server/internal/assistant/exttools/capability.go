package exttools

import (
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// toolAccessRegistry is the manager's ToolAccess predicate, present on every Provider and every partial test owner
// that classifies extension and connector tools.
type toolAccessRegistry interface {
	ToolAccess(name string) (known, readOnly bool)
}

type toolSensitivityReader interface {
	MCPToolSensitivity() map[string]string
}

type toolAudienceReader interface {
	MCPToolAudience() map[string]string
}

// ToolCapability resolves the capability registration of name. Extension and connector tools are classified from the
// owner's live offer manifest (preserving read, write and mixed access) before built-in fallback, so an extension
// cannot shadow a built-in name and inherit its descriptor. Built-in, alias and dispatch tools come from the static
// registry. An unknown tool, an owner that cannot classify it, or a descriptor missing a declared track, sub-domain,
// side-effect class or target extractor fails closed.
func ToolCapability(owner any, name string) (permissionmodel.ToolCapability, bool) {
	if cap, ok := ownerToolCapability(owner, name); ok {
		return cap, true
	}
	if cap, ok := permissionmodel.BuiltinToolCapability(compat.MCPToolIdentity(name)); ok {
		return cap, true
	}
	if known, readOnly := toolAccess(owner, name); known {
		access := "write"
		if readOnly {
			access = "read"
		}
		return extensionToolCapability(owner, name, access)
	}
	return permissionmodel.ToolCapability{}, false
}

func ownerToolCapability(owner any, name string) (permissionmodel.ToolCapability, bool) {
	if owner == nil {
		return permissionmodel.ToolCapability{}, false
	}
	owned := false
	access := ""
	if source, ok := owner.(OfferSource); ok {
		offers := source.ToolOffers()
		if offer, known := offers[name]; known {
			owned = true
			access = offer.AccessClass()
		}
	}
	if !owned {
		if offered, ok := owner.(Offered); ok && offered != nil && offered.ExtensionAssistantTool(name) {
			owned = true
		}
	}
	if !owned {
		if co, ok := owner.(ConnectorOwner); ok && co.ConnectorTool(name) {
			owned = true
		}
	}
	if !owned {
		return permissionmodel.ToolCapability{}, false
	}
	if access == "" {
		if known, readOnly := toolAccess(owner, name); known && readOnly {
			access = "read"
		} else {
			access = "write"
		}
	}
	return extensionToolCapability(owner, name, access)
}

func extensionToolCapability(owner any, name, access string) (permissionmodel.ToolCapability, bool) {
	meta := permissionmodel.ExtensionToolMeta{
		Access:       access,
		ExternalData: TaintsTurn(owner, name),
	}
	if audience, ok := owner.(toolAudienceReader); ok {
		meta.Audience = audience.MCPToolAudience()[name]
	}
	if meta.Audience == "" && OwnerOnlyWrite(owner, name) {
		meta.Audience = "human_external"
	}
	if sensitivity, ok := owner.(toolSensitivityReader); ok {
		meta.Sensitivity = sensitivity.MCPToolSensitivity()[name]
	}
	cap, err := permissionmodel.ExtensionToolDescriptor(name, meta)
	if err != nil {
		return permissionmodel.ToolCapability{}, false
	}
	return cap, true
}

// toolAccess resolves the owner's live access predicate across the full manager (ToolAccess), offer-snapshot owners
// (OfferSource) and partial owners that only implement the Offered predicate.
func toolAccess(owner any, name string) (known, readOnly bool) {
	if access, ok := owner.(toolAccessRegistry); ok {
		return access.ToolAccess(name)
	}
	if source, ok := owner.(OfferSource); ok {
		return source.ToolOffers().Access(name)
	}
	if offered, ok := owner.(Offered); ok && offered != nil && offered.ExtensionAssistantTool(name) {
		return true, false
	}
	if co, ok := owner.(ConnectorOwner); ok && co.ConnectorTool(name) {
		return true, false
	}
	return false, false
}

// ToolCapabilityRefusal returns the model-facing refusal when name is not registered in the capability registry.
func ToolCapabilityRefusal(owner any, name string) (proto.ToolResult, bool) {
	if _, ok := ToolCapability(owner, name); ok {
		return proto.ToolResult{}, false
	}
	return proto.TextResult("unknown tool "+name, true), true
}
