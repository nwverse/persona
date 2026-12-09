package ownerstyle

import (
	"context"
	"time"
)

// The owner style component's test hooks: what only the root's integration tests take of the component, because those
// tests still run it through the whole Service (the inbox's drafts and agents, the knowledge base, the ledger and the
// models). Each goes when the last root test that uses it moves into this package (docs/server/architecture.md "The
// assistant root package"). The names are the component's own: a hook production code could name by accident can
// never be deleted.

// UseToneModel makes the tone adaptation ask m instead of the inbox.triage purpose's model, as the root's tone tests
// did through the Service's field.
func (c *Component) UseToneModel(m outboundToneChatModel) { c.toneAdaptModel = m }

// StyleLookupTimeout is the bound on one lookup of the owner's style (the knowledge base and the ledger), which the
// root's fail-open test shortens.
func StyleLookupTimeout() *time.Duration { return &ownerStyleLookupTimeout }

// StyleSamplesIn are the owner's style samples in source's conversationID, as a draft would get them; no production
// code asks by source and conversation alone.
func (c *Component) StyleSamplesIn(ctx context.Context, source, conversationID string) []string {
	return c.ownerStyleSamples(ctx, source, conversationID)
}

// StyleGuidanceIn is the owner's style guidance (the samples, or the cold-start profile) in source's conversationID.
func (c *Component) StyleGuidanceIn(ctx context.Context, source, conversationID string) Guidance {
	return c.ownerStyleGuidance(ctx, source, conversationID)
}
