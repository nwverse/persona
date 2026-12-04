package extmgr

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// legacyConnectors had rows of their own in Settings › Connectors before the app drew them from GET /api/v1/connectors
// (migration M6): an app from before draws every connector listed as a row of its own, so they are listed only when
// asked for (?all=1), or it would show them twice.
var legacyConnectors = map[string]bool{"lark": true, "mail": true}

func (h *Manager) listedConnectors(ctx context.Context, all bool) []connector.Info {
	h.requestLarkCLIRecovery(ctx)
	h.retryConnectorPreferences(ctx)
	out := []connector.Info{}
	for _, info := range h.connectors.Infos(ctx) {
		if info.ID == "github" && info.Options != nil {
			info.Options = h.withGitHubMutes(ctx, info.Options)
		}
		if info.ID == "mail" {
			info.SyncHealth = h.projectMailSync(h.mailSync(ctx), info.Enabled, info.Inbox, info.Archive)
		} else {
			info.SyncHealth = h.projectConnectorSync(info.ID, info.SyncHealth, info.Inbox, info.Archive)
		}
		h.enrichConnectorInfo(&info)
		h.presentIMessageHold(ctx, &info)
		if all || !legacyConnectors[info.ID] {
			out = append(out, info)
		}
	}
	return out
}

// presentIMessageHold keeps the Settings › Connectors Messages row truthful while only the Hand-to-Persona hold
// (imessage.ai off or Inbox visibility blocking imessage) forces the official package's effective registry switch
// off (#16271, T16271-7). The stored generic switch is the owner's row switch, so when it is on the row reports
// enabled=true and the providerReader's last check (status, error, guide, via and the Mac's display name as the
// module Remote's Status sets Account) instead of the registry's synthetic disabled state. When the stored generic
// switch is itself off, the row stays disabled exactly as the user set it. The built-in module Remote never has a
// providerReader bridge, so its row is untouched.
func (h *Manager) presentIMessageHold(ctx context.Context, info *connector.Info) {
	if info == nil || info.ID != imessagewire.ID {
		return
	}
	surface := h.imessageSurface()
	p, ok := surface.(*providerReader)
	if !ok || p == nil {
		return
	}
	cs, err := h.readConnectorSettings(ctx)
	if err != nil {
		// An unreadable preferences record leaves the registry's own presentation; the next list retries.
		return
	}
	if !h.connectorOn(cs, info.ID) || !h.imessageHeld(info.ID) {
		return
	}
	info.Enabled = true
	status, errText, guide, via := p.lastCheck()
	info.Status = status
	info.Error = errText
	info.Guide = guide
	info.Via = via
	info.Account = p.name
}

// enrichConnectorInfo populates authoritative config_source and auth_mode from the live connector
// and its owning extension manifest (when any), so clients share a single source of truth.
func (h *Manager) enrichConnectorInfo(info *connector.Info) {
	if h == nil || h.connectors == nil || info == nil {
		return
	}
	c := h.connectors.Get(info.ID)
	if c == nil {
		return
	}
	var extID, extSource string
	if owner := h.extensions.ownerOf(c); owner != nil {
		extID = owner.id
	} else if ic, ok := c.(connector.IdentifiedConnector); ok {
		if ident, has := ic.ExtensionIdentity(); has {
			extID, extSource = ident.Extension, ident.Source
		}
	}
	if extID != "" {
		var ext *extension.Extension
		if h.extensions != nil && h.extensions.reg != nil {
			ext = h.extensions.reg.Snapshot(extID)
		}
		if ext != nil {
			extSource = ext.Record.Source
		}
		if extSource == extension.SourceHubJSON {
			info.ConfigSource = connector.ConfigSourceHubConfig
		} else {
			info.ConfigSource = connector.ConfigSourceExtension
		}
		hasManifestAuth := ext != nil && ext.Full != nil && ext.Full.Auth != nil
		hasLogin := slices.Contains(info.Capabilities, string(connector.CapLogin))
		if hasManifestAuth || hasLogin || strings.TrimSpace(info.Account) != "" || info.Status == connector.StateNotSignedIn {
			info.AuthMode = connector.AuthModeAccount
		} else {
			info.AuthMode = connector.AuthModeNone
		}
		return
	}
	if _, isIMessage := c.(imessagewire.Remote); isIMessage || info.ID == imessagewire.ID {
		if h.extensions != nil && h.extensions.reg != nil {
			if p := h.extensions.reg.Snapshot(imessageExtensionID); p != nil &&
				(p.Record.Source == extension.SourceBuiltin || approvedIMessageProvider(p.Record, h.marketSpec)) {
				// The built-in module Remote, or the approved official package's connector under the same id: both are
				// extension-owned rows with no account sign-in (the Mac's privacy grant is the only permission).
				info.ConfigSource = connector.ConfigSourceExtension
			} else {
				info.ConfigSource = connector.ConfigSourceHubConfig
			}
		} else {
			info.ConfigSource = connector.ConfigSourceExtension
		}
		info.AuthMode = connector.AuthModeNone
		return
	}
	info.ConfigSource = connector.ConfigSourceHubConfig
	info.AuthMode = connector.AuthModeAccount
}
