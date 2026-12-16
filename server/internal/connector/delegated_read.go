package connector

import (
	"context"
	"strings"
)

// The call marker is process-local and cannot be supplied as a tool argument.
type delegatedReadKey struct{}
type delegatedRead struct {
	name, source string
	chat         bool
	allowed      []string
}

func WithDelegatedRead(ctx context.Context, name, source string, chat bool, allowed []string) context.Context {
	return context.WithValue(WithoutOwnerCaller(ctx), delegatedReadKey{}, delegatedRead{name, source, chat, allowed})
}

func DelegatedReadOf(ctx context.Context, name string) (source string, chat bool, allowed []string, ok bool) {
	d, ok := ctx.Value(delegatedReadKey{}).(delegatedRead)
	return d.source, d.chat, d.allowed, ok && name == d.name
}

func ChatProvider(c Connector) bool {
	m := c.Manifest()
	return m.Has(CapChats) || m.Has(CapInboxVisibility) || m.Has(CapThreads)
}

// DelegableRead is checked again against the exact connector used by PrepareCall.
// A provider that also declares this name as an action cannot delegate it.
func DelegableRead(c Connector, name string) bool {
	if c == nil || WriteVerb(name) != "" || !c.Manifest().Listed(name) || WorkspaceOperation(name) != "" || !strings.HasPrefix(name, c.ID()+"_") {
		return false
	}
	if actions, ok := As[Actions](c); ok && has(actions.Actions(), name) {
		return false
	}
	t, ok := As[ReadTools](c)
	return ok && has(t.Tools(), name)
}
