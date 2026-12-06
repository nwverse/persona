package assistantwire

import "time"

// InboxExternalGroupMember is one lightweight Inbox row summary inside a read-only external_ref group.
type InboxExternalGroupMember struct {
	ID        ExternalInboxItemID `json:"id"`
	Source    string              `json:"source"`
	Kind      string              `json:"kind,omitempty"`
	Title     string              `json:"title,omitempty"`
	Sender    string              `json:"sender,omitempty"`
	Tier      string              `json:"tier,omitempty"`
	Summary   string              `json:"summary,omitempty"`
	UpdatedAt time.Time           `json:"updated_at"`
	Open      bool                `json:"open"`
	Version   TaskInboxVersion    `json:"version,omitempty"`
}

// InboxExternalGroup is a read-only cross-row aggregation of Inbox items sharing a normalized external_ref.
type InboxExternalGroup struct {
	ExternalRef string                     `json:"external_ref"`
	Provider    ExternalProvider           `json:"provider,omitempty"`
	Kind        ExternalRefKind            `json:"kind,omitempty"`
	Count       int                        `json:"count"`
	OpenCount   int                        `json:"open_count"`
	HighestTier string                     `json:"highest_tier,omitempty"`
	LatestAt    time.Time                  `json:"latest_at"`
	Members     []InboxExternalGroupMember `json:"members"`
}

// InboxExternalGroupsReply is GET /api/v1/inbox/groups's response.
type InboxExternalGroupsReply struct {
	AsOf   time.Time            `json:"as_of"`
	Groups []InboxExternalGroup `json:"groups"`
}
