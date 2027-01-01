package conversationhistory

import (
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
	receipts    OwnerReceipts
	cardAnswers bool
	occupied    map[int]bool
	obs         []receiptObservation
}

type receiptObservation struct {
	it             proto.Item
	allowFirstTurn bool
	botmux         bool
	channelHuman   bool
	candidate      bool
	digest         string
	claim          string
}

// NewReceiptBatch starts a whole-read batch over immutable receipts. cardAnswers must match the projection path
// (true for Options.ReadMessages, which renders ask-card answers; false for the track messages API).
func (r OwnerReceipts) NewReceiptBatch(cardAnswers bool) *ReceiptBatch {
	return &ReceiptBatch{receipts: r, cardAnswers: cardAnswers, occupied: map[int]bool{}}
}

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
	_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	if !ok || digest == "" || b.idUnmatched(it) {
		return idx
	}
	ob.candidate = true
	ob.digest = digest
	return idx
}

// exactMatch mirrors the precise paths of projectMessage and marks every receipt row they hit as occupied.
// A receipt consumed here is never available to a later ID-less message's fallback claim.
func (b *ReceiptBatch) exactMatch(it proto.Item, allowFirstTurn bool, origin assistantwire.AssistantMessageOrigin, senderKind assistantwire.AssistantMessageSenderKind) bool {
	// Channel-wrapper items take only the strict client-id or echoed item-id path; they never use a window claim.
	if it.Botmux != nil {
		if b.receipts.ChannelMatch(it) {
			b.occupyClient(it.ClientMsgID)
			b.occupyItem(it.ID)
			return true
		}
		return false
	}
	if origin != "" || senderKind != "" {
		return false
	}
	matched := false
	if it.ClientMsgID != "" && it.ClientMsgID != assistantshare.FirstTurnReceiptKey {
		if digest, ok := b.receipts.byClientMsgID[it.ClientMsgID]; ok && receiptDigestMatches(it, digest) {
			b.occupyClient(it.ClientMsgID)
			matched = true
		}
	}
	if key := canonicalItemID(it.ID); key != "" {
		if digest, ok := b.receipts.byItemID[key]; ok && receiptDigestMatches(it, digest) {
			b.occupyItem(key)
			matched = true
		}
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

// idUnmatched reports that the item carries a strong client identity that did not verify against a receipt.
// A non-empty client_msg_id absent from the receipt set (for example another person's channel id in a group chat),
// or present with a different digest, must not fall back to a same-text receipt by time window. A transcript item id
// that simply has no backfilled receipt is normal before the echo backfill and does not exclude window matching.
func (b *ReceiptBatch) idUnmatched(it proto.Item) bool {
	if it.ClientMsgID != "" && it.ClientMsgID != assistantshare.FirstTurnReceiptKey {
		digest, ok := b.receipts.byClientMsgID[it.ClientMsgID]
		if !ok || !receiptDigestMatches(it, digest) {
			return true
		}
	}
	if key := canonicalItemID(it.ID); key != "" {
		if digest, ok := b.receipts.byItemID[key]; ok && !receiptDigestMatches(it, digest) {
			return true
		}
	}
	return false
}

func (b *ReceiptBatch) occupyClient(id string) {
	for _, ri := range b.receipts.clientRowIdx[id] {
		b.occupied[ri] = true
	}
}

func (b *ReceiptBatch) occupyItem(id string) {
	for _, ri := range b.receipts.itemRowIdx[canonicalItemID(id)] {
		b.occupied[ri] = true
	}
}

// Resolve builds the whole-batch bipartite edges and accepts only unique one-to-one pairings. A candidate touching
// two receipts is ambiguous; a receipt touched by two candidates is ambiguous as a group. Either side's ambiguity
// leaves every involved item unclaimed (fail closed, keep the original origin).
func (b *ReceiptBatch) Resolve() {
	itemEdges := map[int][]int{}
	rowDegree := map[int]int{}
	for i := range b.obs {
		ob := &b.obs[i]
		if !ob.candidate {
			continue
		}
		for ri, row := range b.receipts.rows {
			if !b.fallbackRowAvailable(ri, row) || row.digest != ob.digest {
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
