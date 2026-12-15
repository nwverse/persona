package platform

import "context"

// Card source context carries the ledger source code point (internal/assistant/card_layers.go) from a component that
// pushes through Base.Push back to the assistant root, which owns the card ledger. The key lives here so the root and
// every component package tag the same value; the string itself is the source constant the root records.
type cardSourceKey struct{}

// WithCardSource returns ctx tagged with source for a push or card made at the call site.
func WithCardSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, cardSourceKey{}, source)
}

// CardSource returns the source tagged on ctx, or "" when the call site named none.
func CardSource(ctx context.Context) string {
	source, _ := ctx.Value(cardSourceKey{}).(string)
	return source
}
