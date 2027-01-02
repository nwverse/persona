package assistantshare

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// SegmentClaimItemPrefix marks a logical-root receipt row claimed by a later physical segment. The root row carries
// this non-matchable sentinel instead of the real bare stem: it is the session-wide atomic write-once lock that
// prevents seg2+ claims from matching seg1 items, while the physical segment row holds the real stem.
const SegmentClaimItemPrefix = "segclaim:"

// SegmentClaimSentinel builds the root-row item_id sentinel for a claim owned by segmentID and stem.
func SegmentClaimSentinel(segmentID, stem string) string {
	return SegmentClaimItemPrefix + segmentID + ":" + stem
}

// CanonicalItemStem reduces a transcript item id to the physical line stem stored on owner receipts. The node's
// session.echo line is the physical item id before its "#<part>" suffix (node echomatch.LineKey), and logical
// segment projection prefixes later segments with "segment:<segment>:". Both forms canonicalize to the same stem.
// The share reader and the conversation-history matcher must apply this identical rule so a write-once receipt
// bound to the stem still verifies a part-suffixed or segment-prefixed ledger item. The segment-claim sentinel
// canonicalizes to empty so it can never match a transcript item.
func CanonicalItemStem(id string) string {
	if strings.HasPrefix(id, SegmentClaimItemPrefix) {
		return ""
	}
	if _, source, ok := proto.ParseSegmentItemID(id); ok {
		id = source
	}
	if i := strings.LastIndexByte(id, '#'); i >= 0 {
		id = id[:i]
	}
	return id
}

// ScopedReceiptItemKey names an item-id receipt for the physical conversation pair (machine, session) it was
// loaded from. The share projection merges receipts across a logical conversation's segments, so a bare stem must
// not verify an item in another physical segment that reused the same stem. Client-msg-id receipts stay global and
// are stored under their raw client id. It returns "" for an empty pair or a stem that canonicalizes to empty
// (for example a malformed "#0" id), so callers fail closed instead of colliding on a shared empty key.
func ScopedReceiptItemKey(machineID, physicalSessionID, itemID string) string {
	stem := CanonicalItemStem(itemID)
	if machineID == "" || physicalSessionID == "" || stem == "" {
		return ""
	}
	return "item\x00" + machineID + "\x00" + physicalSessionID + "\x00" + stem
}
