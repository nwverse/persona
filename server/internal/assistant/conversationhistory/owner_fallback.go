package conversationhistory

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// ownerReceiptClockSlack covers small hub/node clock skew before the receipt was recorded at message entry.
	ownerReceiptClockSlack = 30 * time.Second
	// ownerReceiptQueueWindow covers busy queue-operation delays before the engine writes the transcript line.
	// The node's own echo matching allows a wider EchoWithin (2h) for line correlation; receipt fallback stays tighter
	// because digest equality plus strict one-to-one pairing is its only identity proof.
	ownerReceiptQueueWindow = 15 * time.Minute
)

// ReceiptBatch is one read's local, mutable fallback matching state. OwnerReceipts stays immutable and safe for
// concurrent single-item lookups; a ReceiptBatch itself is used by one projection and is not shared across goroutines.
type ReceiptBatch struct {
	receipts        OwnerReceipts
	cardAnswers     bool
	fallbackEnabled bool
	occupied        map[int]bool
	obs             []receiptObservation
}

type receiptObservation struct {
	it             proto.Item
	allowFirstTurn bool
	botmux         bool
	channelHuman   bool
	candidate      bool
	digest         string
	claim          string
	claimRow       int
}

// NewReceiptBatch starts a whole-read batch over immutable receipts. cardAnswers must match the projection path
// (true for Options.ReadMessages, which renders ask-card answers; false for the track messages API).
func (r OwnerReceipts) NewReceiptBatch(cardAnswers bool) *ReceiptBatch {
	return &ReceiptBatch{receipts: r, cardAnswers: cardAnswers, fallbackEnabled: true, occupied: map[int]bool{}}
}

// SetFallbackEnabled turns unnumbered digest/window claims on or off. Partial reads (nonzero after_seq/since or a
// limit/page truncation) disable them so a locally unique pairing cannot be persisted from incomplete history.
func (b *ReceiptBatch) SetFallbackEnabled(enabled bool) { b.fallbackEnabled = enabled }

// Observe records one scanned item in order. Exact id matches immediately consume their receipt rows; digest and
// time-window candidates are resolved once after the whole batch is known. The returned index is used with
// FallbackDigest.
func (b *ReceiptBatch) Observe(it proto.Item, allowFirstTurn bool) int {
	idx := len(b.obs)
	b.obs = append(b.obs, receiptObservation{it: it, allowFirstTurn: allowFirstTurn})
	ob := &b.obs[idx]
	if it.Role != "user" || it.Kind != proto.KindText {
		return idx
	}
	origin, senderKind := ClassifyOrigin(it)
	if b.cardAnswers && it.From == "" && it.Botmux == nil {
		if _, ok := ownerCardAnswerText(it); ok {
			return idx
		}
	}
	if isAutomatedUserItem(it, origin) {
		return idx
	}
	var draft assistantwire.AssistantMessage
	if !applyUserText(&draft, it) {
		return idx
	}
	ob.botmux = it.Botmux != nil
	ob.channelHuman = origin == assistantwire.AssistantMessageOriginChannelHuman
	if b.exactMatch(it, allowFirstTurn, origin, senderKind) {
		return idx
	}
	if it.FullSize != 0 || it.TS.IsZero() {
		return idx
	}
	// Window fallback is only for messages that lost their client id: an id-bearing message had its precise
	// lookup tried above and must not claim another receipt by time window (group senders, retries, spoofed ids).
	if it.ClientMsgID != "" || b.itemIDMismatch(it) {
		return idx
	}
	_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	if !ok || digest == "" {
		return idx
	}
	ob.candidate = true
	ob.digest = digest
	return idx
}

// exactMatch mirrors the precise paths of projectMessage and marks every receipt row they hit as occupied.
// A receipt consumed here is never available to a later ID-less message's fallback claim.
func (b *ReceiptBatch) exactMatch(it proto.Item, allowFirstTurn bool, origin assistantwire.AssistantMessageOrigin, senderKind assistantwire.AssistantMessageSenderKind) bool {
	// Channel-wrapper items take only the strict client-id or echoed item-id path, gated on a recognized channel
	// human sender; they never use a window claim.
	if it.Botmux != nil {
		if origin != assistantwire.AssistantMessageOriginChannelHuman {
			return false
		}
		rows := b.receipts.channelMatchRows(it)
		if len(rows) == 0 {
			return false
		}
		for _, ri := range rows {
			b.occupied[ri] = true
		}
		return true
	}
	if origin != "" || senderKind != "" {
		return false
	}
	matched := false
	for _, ri := range b.receipts.clientMatchRows(it, false, false) {
		b.occupied[ri] = true
		matched = true
	}
	for _, ri := range b.receipts.itemMatchRows(it, true, false) {
		b.occupied[ri] = true
		matched = true
	}
	if allowFirstTurn && it.ClientMsgID == "" && b.receipts.hasFirstTurn &&
		strictReceiptDigestMatches(it, b.receipts.firstTurnDigest) {
		for _, ri := range b.receipts.firstTurnRows {
			b.occupied[ri] = true
		}
		matched = true
	}
	return matched
}

// itemIDMismatch reports an echoed item id whose scoped receipt digest differs. A line identity that points at a
// different receipt must not window-claim another one. An item without a backfilled item_id is the normal pre-echo
// state and does not exclude matching.
func (b *ReceiptBatch) itemIDMismatch(it proto.Item) bool {
	for _, ri := range b.receipts.itemRows(it) {
		if !receiptDigestMatches(it, b.receipts.rows[ri].digest) {
			return true
		}
	}
	return false
}

// Resolve builds the whole-batch bipartite edges and accepts only unique one-to-one pairings. A candidate touching
// two receipts is ambiguous; a receipt touched by two candidates is ambiguous as a group. Either side's ambiguity
// leaves every involved item unclaimed (fail closed, keep the original origin).
func (b *ReceiptBatch) Resolve() {
	itemEdges := map[int][]int{}
	rowDegree := map[int]int{}
	for i := range b.obs {
		ob := &b.obs[i]
		if !ob.candidate || !b.fallbackEnabled {
			continue
		}
		for ri, row := range b.receipts.rows {
			if !b.fallbackRowAvailable(ri, row) || row.digest != ob.digest {
				continue
			}
			// Fallback edges obey the same logical-segment scope as exact item-id matches, so a later segment's
			// item cannot window-claim an earlier segment's unnumbered receipt.
			if !rowScopeAccepts(row.scope, ob.it) {
				continue
			}
			if !receiptInWindow(ob.it.TS, row.createdAt) {
				continue
			}
			// A recognized channel-human (Botmux user) item may only claim a receipt a channel send recorded: an
			// app receipt must never be attributed to another person's group-chat message. An unrecognized Botmux
			// sender type is not channel_human and gets no window claim at all. Plain items may use any receipt.
			if ob.botmux && (!ob.channelHuman || !channel.ExternalClientMsgID(row.clientMsgID)) {
				continue
			}
			itemEdges[i] = append(itemEdges[i], ri)
			rowDegree[ri]++
		}
	}
	for i, rows := range itemEdges {
		if len(rows) != 1 {
			continue
		}
		ri := rows[0]
		if rowDegree[ri] != 1 {
			continue
		}
		b.obs[i].claim = b.receipts.rows[ri].digest
		b.obs[i].claimRow = ri
	}
}

// Claim durably binds each unique fallback claim to the transcript item stem through the conditional
// item_id write. A lost race (another read already bound the receipt), a write error, or an item without a stable
// id clears the claim so the message is not promoted. This makes the one-to-one guarantee hold across after_seq and
// paginated reads, not only within one batch. It is a no-op when the store has no claim seam (e.g. trackapi).
func (b *ReceiptBatch) Claim(ctx context.Context, store any) {
	cs, ok := store.(OwnerReceiptClaimStore)
	if !ok || cs == nil {
		return
	}
	// A pre-# stem shared by several coalesced sends (EchoRecord.Parts) within the same logical segment cannot
	// identify one item. Do not bind a receipt to that shared stem, and clear the in-memory claim so a later
	// same-stem truncated item is not promoted. Count by (segment scope, stem) so same-named physical lines in
	// different segments are not conflated.
	stemCount := map[string]int{}
	for _, ob := range b.obs {
		// Count every user-text part sharing a scoped stem, including parts that already matched precisely or are
		// truncated (candidate=false): coalesced sends are distinguished by #parts, and excluding those parts would
		// let a remaining candidate bind the shared stem. Non-text media blocks are not sends and are excluded.
		if ob.it.Role != "user" || ob.it.Kind != proto.KindText {
			continue
		}
		if key := scopedStemKey(ob.it); key != "" {
			stemCount[key]++
		}
	}
	for i := range b.obs {
		ob := &b.obs[i]
		if ob.claim == "" {
			continue
		}
		if ob.claimRow < 0 || ob.claimRow >= len(b.receipts.rows) {
			ob.claim = ""
			continue
		}
		row := b.receipts.rows[ob.claimRow]
		itemID := canonicalItemID(ob.it.ID)
		if itemID == "" || stemCount[scopedStemKey(ob.it)] > 1 {
			ob.claim = ""
			continue
		}
		won, err := cs.ClaimOwnerReceiptItemID(ctx, row.machineID, row.sessionID, row.clientMsgID, itemID)
		if err != nil || !won {
			ob.claim = ""
			continue
		}
		// The claim binds the logical-root row. For an item projected from a later physical segment, mirror the
		// bound receipt onto that segment pair so the share export's per-segment receipt load reaches it. The mirror
		// is best-effort: the root binding itself already serves read-side verification.
		physM, physS := row.machineID, row.sessionID
		if segID, _, ok := proto.ParseSegmentItemID(ob.it.ID); ok {
			if pair, ok := b.receipts.segmentPairs[segID]; ok {
				physM, physS = pair[0], pair[1]
			}
		}
		if physM != row.machineID || physS != row.sessionID {
			_ = cs.MirrorReceiptItemID(ctx, row.machineID, row.sessionID, row.clientMsgID, itemID, physM, physS)
		}
	}
}

// FallbackDigest returns the digest of the unique receipt claim resolved for observation index i, or "".
func (b *ReceiptBatch) FallbackDigest(i int) string {
	if i < 0 || i >= len(b.obs) {
		return ""
	}
	return b.obs[i].claim
}

func (b *ReceiptBatch) fallbackRowAvailable(ri int, row ownerReceiptRow) bool {
	if b.occupied[ri] || row.itemID != "" || row.digest == "" || row.createdAt.IsZero() {
		return false
	}
	// The reserved first-turn receipt has its own allowFirstTurn path and is never window-claimed; A2A ids are
	// manager-assigned relays, not owner sends.
	if row.clientMsgID == assistantshare.FirstTurnReceiptKey ||
		strings.HasPrefix(row.clientMsgID, proto.A2ADeliveryPrefix) {
		return false
	}
	return true
}

func receiptInWindow(itemTS, created time.Time) bool {
	return !itemTS.Before(created.Add(-ownerReceiptClockSlack)) &&
		!itemTS.After(created.Add(ownerReceiptQueueWindow))
}

// scopedStemKey namespaces a canonical line stem by the projected logical segment prefix ("" for the first
// segment), so coalesced-send detection is per physical transcript line rather than across segments.
func scopedStemKey(it proto.Item) string {
	segID := ""
	if seg, _, ok := proto.ParseSegmentItemID(it.ID); ok {
		segID = seg
	}
	stem := canonicalItemID(it.ID)
	if stem == "" {
		return ""
	}
	return segID + "\x00" + stem
}
