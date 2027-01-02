package conversationhistory

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// canonicalItemID aligns the echo line stem stored in assistant_share_receipts.item_id with the transcript item
// ids the read projection carries. It is the same stem rule the share projection uses (assistantshare.CanonicalItemStem).
func canonicalItemID(id string) string {
	return assistantshare.CanonicalItemStem(id)
}

// OwnerReceiptStore reads durable write-once owner-typed text receipts (assistant_share_receipts).
type OwnerReceiptStore interface {
	AssistantShareReceipts(ctx context.Context, machine, session string) ([]db.AssistantShareReceipt, error)
}

// OwnerReceiptClaimStore durably binds a uniquely fallback-claimed receipt to the transcript item stem. The
// conditional UPDATE only wins while item_id is empty, so a later paginated/read call can never reuse the receipt.
type OwnerReceiptClaimStore interface {
	ClaimOwnerReceiptItemID(ctx context.Context, machine, session, clientMsgID, itemID string) (bool, error)
	// MirrorReceiptItemID copies the logical-root receipt onto the physical segment pair owning a later-segment
	// item, so the share projection's per-segment receipt load can verify it without binding the root row's stem.
	MirrorReceiptItemID(ctx context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error
	// ClaimSegmentReceiptItemID write-once inserts that segment mirror and reports whether the claim won.
	ClaimSegmentReceiptItemID(ctx context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) (bool, error)
}

// OwnerReceipts is an immutable, read-only lookup built from durable assistant_share_receipts rows for one
// conversation read. It performs no locking or write side effects and fails closed when empty or unmatched.
type OwnerReceipts struct {
	textByClientMsg map[string]string // client_msg_id -> original owner-typed text
	firstTurnDigest string
	firstTurnText   string
	hasFirstTurn    bool
	// rows keeps every receipt in creation order with its timestamps, so a batch fallback matcher can run
	// digest-and-time-window claims without mutating this lookup. The maps above keep their exact-match semantics.
	rows          []ownerReceiptRow
	clientRowIdx  map[string][]int // client_msg_id -> row indexes
	itemRowIdx    map[string][]int // canonical item stem -> row indexes
	firstTurnRows []int
	// loadComplete is false when a required receipt/segment lookup failed, so fallback claims must stay disabled.
	loadComplete bool
	// clearFloor reports that the logical conversation has an accepted clear floor. A clear omits pre-clear items
	// from the page while their receipts remain loaded (including root-scoped rows), so fallback claims must be
	// disabled for such reads. An explicit zero-offset boundary (ClearFloorSeq pointer to 0) still counts: it may
	// be paired with a positive ClearFloorOrdinal that drops older segments even though no positive seq is stored.
	clearFloor bool
	// segmentPairs maps a logical segment id to its physical (machine, session) pair, used to mirror a root-row
	// fallback claim onto the segment that owns the item for the share projection's per-segment receipt load.
	segmentPairs map[string][2]string
}

// Logical segment scope for a receipt row. The logical root pair is unrestricted: app sends recorded there are
// projected with a later segment prefix, so its receipt must match every segment's item ids. The first/independent
// physical segment is root-only (unprefixed ids); ordinal>1 physical segments are strictly scoped to their id.
const (
	scopeAny      = "*"
	scopeRootOnly = "__root_only__"
	// assistantShareReceiptLimit mirrors the store query LIMIT that caps AssistantShareReceipts.
	assistantShareReceiptLimit = 10001
)

// ownerReceiptRow is one durable receipt as the fallback matcher needs it. scope is one of the scope* values or a
// strict logical segment id.
type ownerReceiptRow struct {
	machineID   string
	sessionID   string
	clientMsgID string
	itemID      string
	scope       string
	digest      string
	createdAt   time.Time
}

// NewOwnerReceipts builds an immutable OwnerReceipts lookup from persisted receipt rows.
// The reserved FirstTurnReceiptKey is kept separate from client_msg_id matching so callers cannot spoof it.
func NewOwnerReceipts(rows []db.AssistantShareReceipt) OwnerReceipts {
	return newOwnerReceipts(rows, nil, true)
}

// newOwnerReceipts tags each row with the logical segment scope of its (machine, session) pair. A nil pairSeg
// (the exported constructor's direct/test callers) gives every row the unrestricted scope. complete records whether
// every required receipt/segment lookup succeeded; incomplete loads disable fallback claims.
func newOwnerReceipts(rows []db.AssistantShareReceipt, pairSeg map[[2]string]string, complete bool) OwnerReceipts {
	if len(rows) == 0 {
		return OwnerReceipts{loadComplete: complete}
	}
	var out OwnerReceipts
	out.loadComplete = complete
	for _, r := range rows {
		idx := len(out.rows)
		scope := scopeAny
		if pairSeg != nil {
			if s, ok := pairSeg[[2]string{r.MachineID, r.SessionID}]; ok {
				scope = s
			} else {
				scope = scopeRootOnly
			}
		}
		out.rows = append(out.rows, ownerReceiptRow{
			machineID:   r.MachineID,
			sessionID:   r.SessionID,
			clientMsgID: r.ClientMsgID,
			itemID:      r.ItemID,
			scope:       scope,
			digest:      r.ContentDigest,
			createdAt:   r.CreatedAt,
		})
		if r.ClientMsgID == assistantshare.FirstTurnReceiptKey {
			if !out.hasFirstTurn {
				out.hasFirstTurn = true
				out.firstTurnDigest = r.ContentDigest
				out.firstTurnText = r.OwnerTypedText
			}
			out.firstTurnRows = append(out.firstTurnRows, idx)
		} else if r.ClientMsgID != "" {
			if out.clientRowIdx == nil {
				out.clientRowIdx = map[string][]int{}
			}
			out.clientRowIdx[r.ClientMsgID] = append(out.clientRowIdx[r.ClientMsgID], idx)
			if out.textByClientMsg == nil {
				out.textByClientMsg = map[string]string{}
			}
			if _, exists := out.textByClientMsg[r.ClientMsgID]; !exists {
				out.textByClientMsg[r.ClientMsgID] = r.OwnerTypedText
			}
		}
		if key := canonicalItemID(r.ItemID); key != "" {
			if out.itemRowIdx == nil {
				out.itemRowIdx = map[string][]int{}
			}
			out.itemRowIdx[key] = append(out.itemRowIdx[key], idx)
		}
	}
	return out
}

// itemRows returns receipt row indexes whose stored stem matches it.ID and whose scope accepts the projected id's
// segment prefix. The logical root scope (scopeAny) matches every segment; the first/independent segment scope matches
// only unprefixed ids; ordinal>1 physical segments match their own prefix.
func (r OwnerReceipts) itemRows(it proto.Item) []int {
	stem := canonicalItemID(it.ID)
	var out []int
	for _, ri := range r.itemRowIdx[stem] {
		if itemIDRowAccepts(r.rows[ri].scope, it) {
			out = append(out, ri)
		}
	}
	return out
}

// rowScopeAccepts applies the same three-state scope to exact item-id matches and fallback receipt edges.
func rowScopeAccepts(scope string, it proto.Item) bool {
	segID := ""
	prefixed := false
	if seg, _, ok := proto.ParseSegmentItemID(it.ID); ok {
		segID, prefixed = seg, true
	}
	switch scope {
	case scopeAny:
		return true
	case scopeRootOnly:
		return !prefixed
	default:
		return scope == segID
	}
}

// itemIDRowAccepts narrows root-scope item-id matches to the root/first physical segment. A real root-row stem is
// echoed from seg1; seg2+ items carry a segment prefix and must verify through the physical mirror row instead.
func itemIDRowAccepts(scope string, it proto.Item) bool {
	if scope == scopeAny {
		_, _, prefixed := proto.ParseSegmentItemID(it.ID)
		return !prefixed
	}
	return rowScopeAccepts(scope, it)
}

// clientRows returns the receipt rows for a client_msg_id.
func (r OwnerReceipts) clientRows(clientMsgID string) []int {
	return r.clientRowIdx[clientMsgID]
}

// matchRows verifies digest for rows. When strict it requires a complete text and exact digest; otherwise a receipt
// with an empty digest (legacy row) is accepted. channelOnly restricts to channel-connector client ids.
func matchRows(it proto.Item, rows []int, strict, channelOnly bool, r OwnerReceipts) []int {
	var matched []int
	for _, ri := range rows {
		row := r.rows[ri]
		if channelOnly && !channel.ExternalClientMsgID(row.clientMsgID) {
			continue
		}
		ok := strictReceiptDigestMatches(it, row.digest)
		if !strict {
			ok = receiptDigestMatches(it, row.digest)
		}
		if ok {
			matched = append(matched, ri)
		}
	}
	return matched
}

func (r OwnerReceipts) clientMatchRows(it proto.Item, strict, channelOnly bool) []int {
	return matchRows(it, r.clientRows(it.ClientMsgID), strict, channelOnly, r)
}

func (r OwnerReceipts) itemMatchRows(it proto.Item, strict, channelOnly bool) []int {
	return matchRows(it, r.itemRows(it), strict, channelOnly, r)
}

// OwnerText returns the persisted original owner text for clientMsgID. The reserved first-turn key is accepted only
// when allowFirstTurn is true, so a later turn cannot read the first turn's text.
func (r OwnerReceipts) OwnerText(clientMsgID string, allowFirstTurn bool) string {
	if clientMsgID != "" {
		if text, ok := r.textByClientMsg[clientMsgID]; ok {
			return text
		}
	}
	if allowFirstTurn {
		return r.firstTurnText
	}
	return ""
}

// LoadOwnerReceipts loads persisted write-once owner receipts for conversation (machine, session), including any
// logical conversation segments and machine aliases known to opts. Errors or unsupported stores fail closed.
func (o Options) LoadOwnerReceipts(ctx context.Context, store any, machine, session string) OwnerReceipts {
	rs, ok := store.(OwnerReceiptStore)
	if !ok || rs == nil || machine == "" || session == "" {
		return OwnerReceipts{}
	}
	type key struct{ machine, session string }
	seen := map[key]bool{}
	pairSeg := map[[2]string]string{}
	var rows []db.AssistantShareReceipt
	loadComplete := true

	var lc *db.LogicalConversation
	if o.logical != nil {
		got, err := o.logical(machine, session)
		if err != nil {
			// A lookup error means segment scope is not known complete; disable fallback claims. A (nil, nil)
			// result is the ordinary non-logical session and stays complete.
			loadComplete = false
		} else if got != nil {
			lc = got
		}
		if lc == nil {
			got, err := o.resolveLogicalRoot(session)
			if err != nil {
				loadComplete = false
			} else if got != nil {
				lc = got
			}
		}
	}
	// scopeFor classifies a loaded (machine, session) pair: logical root receipts are unrestricted; ordinal>1
	// physical segments are strict; ordinal1/direct/alias pairs are root-only. Machine aliases share the session id.
	scopeFor := func(m, sid string) string {
		// Without logical metadata there is no segment namespace to enforce; keep the unrestricted scope so a
		// projected segment-prefixed id still verifies, with digest disambiguation across same stems.
		if lc == nil {
			return scopeAny
		}
		if sid == lc.SessionID && (m == lc.MachineID || o.sameMachine != nil && o.sameMachine(m, lc.MachineID)) {
			return scopeAny
		}
		for _, seg := range lc.Segments {
			if sid != seg.SessionID {
				continue
			}
			if m == seg.MachineID || (o.sameMachine != nil && o.sameMachine(m, seg.MachineID)) {
				if seg.Ordinal > 1 {
					return seg.ID
				}
				return scopeRootOnly
			}
		}
		return scopeRootOnly
	}
	add := func(m, sid string) {
		if m == "" || sid == "" {
			return
		}
		k := [2]string{m, sid}
		if _, ok := pairSeg[k]; !ok {
			pairSeg[k] = scopeFor(m, sid)
		}
		sk := key{m, sid}
		if seen[sk] {
			return
		}
		seen[sk] = true
		got, err := rs.AssistantShareReceipts(ctx, m, sid)
		if err != nil {
			loadComplete = false
			return
		}
		// The store caps a read at 10001 rows; a capped candidate set can hide a same-digest row and make a
		// fallback edge falsely unique, so disable fallback claims for this load.
		if len(got) >= assistantShareReceiptLimit {
			loadComplete = false
		}
		rows = append(rows, got...)
	}
	add(machine, session)
	if o.sameMachine != nil {
		for _, m := range o.machines {
			if m != "" && o.sameMachine(m, machine) {
				add(m, session)
			}
		}
	}
	if lc != nil {
		add(lc.MachineID, lc.SessionID)
		for _, seg := range lc.Segments {
			add(seg.MachineID, seg.SessionID)
		}
	}
	out := newOwnerReceipts(rows, pairSeg, loadComplete)
	if lc != nil {
		if lc.ClearFloorSeq != nil || lc.ClearFloorOrdinal > 0 {
			out.clearFloor = true
		}
		out.segmentPairs = make(map[string][2]string, len(lc.Segments))
		for _, seg := range lc.Segments {
			out.segmentPairs[seg.ID] = [2]string{seg.MachineID, seg.SessionID}
		}
	}
	return out
}

// Matches reports whether it is corroborated by a durable write-once owner receipt.
// allowFirstTurn must be true only for the very first user text item of a conversation read from seq 0.
func (r OwnerReceipts) Matches(it proto.Item, allowFirstTurn bool) bool {
	if it.Role != "user" || it.Kind != proto.KindText {
		return false
	}
	if it.ClientMsgID != "" && it.ClientMsgID != assistantshare.FirstTurnReceiptKey {
		if len(r.clientMatchRows(it, false, false)) > 0 {
			return true
		}
	}
	if len(r.itemMatchRows(it, true, false)) > 0 {
		return true
	}
	if allowFirstTurn && it.ClientMsgID == "" && r.hasFirstTurn {
		return strictReceiptDigestMatches(it, r.firstTurnDigest)
	}
	return false
}

// ChannelMatch reports an exact, complete channel receipt for a Botmux/channel-wrapped item, by its channel client id
// or the transcript line id echoed after the fact. Both paths enforce channel provenance so a group sender cannot match
// an app receipt; it never uses the lenient digest shortcut or a time window.
func (r OwnerReceipts) ChannelMatch(it proto.Item) bool {
	return len(r.clientMatchRows(it, true, true)) > 0 || len(r.itemMatchRows(it, true, true)) > 0
}

// channelMatchRows returns the verified channel-only receipt rows for a Botmux item.
func (r OwnerReceipts) channelMatchRows(it proto.Item) []int {
	var out []int
	out = append(out, r.clientMatchRows(it, true, true)...)
	out = append(out, r.itemMatchRows(it, true, true)...)
	return out
}

func strictReceiptDigestMatches(it proto.Item, wantDigest string) bool {
	if wantDigest == "" || it.FullSize > 0 {
		return false
	}
	_, got, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	return ok && got == wantDigest
}

func receiptDigestMatches(it proto.Item, wantDigest string) bool {
	if wantDigest == "" || it.FullSize > 0 {
		return true
	}
	_, got, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	return ok && got == wantDigest
}

// ReadMessages reads up to limit projected messages from c starting after afterSeq, bounded by since/until and
// scanning at most maxPages pages from the node. Owner direct input is verified from durable assistant_share_receipts.
// All scanned items (including items skipped by since) feed one whole-call receipt batch, so a receipt consumed by an
// older item is never claimed again across the time boundary.
func (o Options) ReadMessages(
	ctx context.Context,
	store any,
	c proto.Session,
	after int,
	since, until time.Time,
	limit, maxPages int,
) (assistantwire.AssistantMessagesResult, error) {
	out := assistantwire.AssistantMessagesResult{Messages: []assistantwire.AssistantMessage{}}
	receipts := o.LoadOwnerReceipts(ctx, store, c.MachineID, c.SessionID)
	batch := receipts.NewReceiptBatch(true)
	startAfter := after
	// fallback claims are only durable when the scan covers the full eligible window. A nonzero after_seq/since or a
	// page/limit truncation observes only part of history; exact item_id verification still runs, but no unnumbered
	// window claim is persisted from the partial batch.
	truncated := false
	lastMore := false
	seenUserItem := after > 0
	type pendingItem struct {
		it             proto.Item
		allowFirstTurn bool
		claimIndex     int
	}
	var pending []pendingItem
	flush := func() assistantwire.AssistantMessagesResult {
		batch.SetFallbackEnabled(receipts.loadComplete && !receipts.clearFloor &&
			startAfter == 0 && since.IsZero() && !truncated)
		batch.Resolve()
		// Persist each unique fallback binding before projecting so the claim is cross-read one-to-one.
		batch.Claim(ctx, store)
		for _, p := range pending {
			claim := batch.FallbackDigest(p.claimIndex)
			msg, ok := projectMessage(p.it, receipts, p.allowFirstTurn, true, claim)
			if !ok {
				continue
			}
			out.Messages = append(out.Messages, msg)
		}
		return out
	}
	for range maxPages {
		var page struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		}
		if err := o.call(ctx, c.MachineID, assistantwire.DeviceSessionItems,
			map[string]any{"session_id": c.SessionID, "after_seq": after, "lazy_images": true}, &page); err != nil {
			return out, err
		}
		more := page.MoreAfter
		lastMore = more
		lastEmittedSeq := 0
		for _, it := range page.Items {
			if it.Seq <= after { // a node that does not page by after_seq answers everything
				continue
			}
			after = it.Seq
			isFirstUser := false
			if it.Kind == proto.KindText && it.Role == "user" {
				if !seenUserItem {
					isFirstUser = true
					seenUserItem = true
				}
			}
			if !until.IsZero() && !it.TS.IsZero() && !it.TS.Before(until) {
				// The until boundary can still leave window-eligible candidates after it unobserved, so the batch is
				// partial; disable fallback claims/persistence rather than binding from the local subset.
				truncated = true
				result := flush()
				// If the output limit was already reached earlier in this page, unemitted in-range items remain
				// between the last emitted seq and this until boundary; keep a cursor so the next read fetches them
				// instead of treating the time boundary as the end of the whole conversation.
				if len(pending) == limit {
					next := lastEmittedSeq
					result.NextSeq = &next
				}
				return result, nil
			}
			inSince := since.IsZero() || !it.TS.Before(since)
			// Observe every item of the page even after the output limit: the batch ambiguity decision must see
			// the same-page candidates before it resolves a claim.
			claimIndex := batch.Observe(it, isFirstUser)
			if !inSince {
				continue
			}
			// The receipt only refines origin; inclusion is decided without it.
			if _, ok := projectMessage(it, receipts, isFirstUser, true, ""); !ok {
				continue
			}
			if len(pending) < limit {
				pending = append(pending, pendingItem{it: it, allowFirstTurn: isFirstUser, claimIndex: claimIndex})
				lastEmittedSeq = it.Seq
			}
		}
		if len(pending) == limit {
			// Later pages may still hold window candidates; mark the scan truncated so the partial batch does not
			// persist a fallback claim. The cursor is the last emitted message, not the last scanned item.
			truncated = more
			result := flush()
			next := lastEmittedSeq
			result.NextSeq = &next
			return result, nil
		}
		if !more || len(page.Items) == 0 {
			return flush(), nil // natural end: NextSeq stays nil as the paging contract requires
		}
	}
	truncated = lastMore
	result := flush()
	next := after // scanned as far as one call goes: more on the next
	result.NextSeq = &next
	return result, nil
}
