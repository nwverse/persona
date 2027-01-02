package connectorwire

import "time"

// SubscriptionRow is one subscriptions table row: Data is the subscription JSON
// as internal/subscriptions keeps it.
type SubscriptionRow struct {
	ID, Connector, Source string
	Revision              int64
	Data                  []byte
	LeaseUntil            *time.Time
	CreatedAt, UpdatedAt  time.Time
}

// SubscriptionSeenRow is a dedup key a subscription run adds to subscription_seen.
type SubscriptionSeenRow struct {
	UID, ContentHash string
}

// SubscriptionItemRow is an item a subscription run holds for the destinations.
// Seq and CreatedAt are the stored row's (read back by SubscriptionItems; a run's
// commit sets them itself).
type SubscriptionItemRow struct {
	Seq       int64
	UID       string
	Data      []byte
	CreatedAt time.Time
}

// SubscriptionItemsQuery picks a subscription's held items: those stored at or
// after Since, after seq After, at most Limit of them (none: all; oldest first,
// or the newest Limit when Newest), always returned in seq order. UIDs, when set,
// picks only those (a things recipe's latest answer, #13637).
type SubscriptionItemsQuery struct {
	After  int64
	Since  time.Time
	Limit  int
	Newest bool
	UIDs   []string
}
