package extwire

import "github.com/nwverse/persona/server/internal/wireids"

// OverviewLayout is Overview as the user arranged it, resolved against the cards there are now, for a client that draws
// it as it comes: `overview` in the answer of GET /api/v1/extensions/-/ui?overview=1 (docs/protocol/protocol.md
// "Navigation").
type OverviewLayout struct {
	// Phone says the user's phones follow Items.
	Phone bool `json:"phone"`
	// Items are every card and every section there is, each once, in order. One a client does not draw is passed over.
	Items []OverviewItem `json:"items"`
}

// OverviewCardID names one of an extension's overview_card places.
type OverviewCardID string

// OverviewItem is a card (the extension that draws it and the card's id) or one of Overview's own sections, whether it
// is hidden and a card's width ("full": the whole row).
type OverviewItem struct {
	Extension wireids.ExtensionID `json:"extension,omitempty"`
	ID        OverviewCardID      `json:"id,omitempty"`
	Section   string              `json:"section,omitempty"`
	Hidden    bool                `json:"hidden,omitempty"`
	Span      string              `json:"span,omitempty"`
}
