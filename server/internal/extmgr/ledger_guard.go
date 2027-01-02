package extmgr

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
)

// ledgerGuardWait bounds the assistant's answer to a ledger check; no answer is no.
const ledgerGuardWait = 5 * time.Second

// A successful check never replaces authorization at the actual write.
func (h *Manager) ledgerGuard(ctx context.Context, action string, c connector.LetThrough) connector.LedgerDecision {
	d := connector.LedgerDecision{Ledger: c.Ledger, Resource: c.Resource}
	if c.Kind != connector.ThroughLedger || c.Ledger != connectorwire.LedgerRulebook || c.Extension == "" || c.Resource == "" || c.Conversation == "" {
		return d
	}
	if h.extensions == nil || h.extensions.reg == nil || !h.extensions.reg.HubScopeGranted(c.Extension, extension.ScopeAssistantEntriesWrite) {
		return d
	}
	check, cancel := context.WithTimeout(ctx, ledgerGuardWait)
	defer cancel()
	res, err := buswire.Call(check, assistantCaller(h.callAssistant), assistantwire.RulebookWriterCheckMethod,
		assistantwire.RulebookWriterCheckParams{Rulebook: c.Resource, Conversation: c.Conversation})
	if err != nil {
		h.logf("write gate: ledger check for %s: %v", action, err)
		return d
	}
	d.Allowed, d.AllowedRoles = res.Allowed, res.AllowedRoles
	return d
}
