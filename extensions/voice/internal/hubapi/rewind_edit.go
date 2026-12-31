package hubapi

// Typed identifiers and closed sets for in-place message editing and read-only history branches (#18238).
type (
	// BranchID identifies one persisted or transcript-derived historical branch snapshot (for example "br_<hex>").
	BranchID string
	// BranchGroupID identifies all versions anchored at the same edit/rewind point (for example "bg_<hex>").
	BranchGroupID string
	// ItemID identifies a transcript item across active and historical branches (for example "<uuid>#0").
	ItemID string
	// LineUUID identifies one JSONL transcript record line in a Claude parentUuid tree.
	LineUUID string
	// FeedID identifies one assistant_feed row attributed to a conversation or historical branch.
	FeedID string
)
