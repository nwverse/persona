package feedwindow

// Real-code JSONL trace emitter for the bounded ChatTimelineU7 TLA+ model
// (spec/formal/ux/chat-timeline/ChatTimelineU7.tla). The driver below exercises the production
// causal-anchor paths in this package (ResolveWrite, NormalizeFeedItem, Retracts,
// FilterAfterClearFence and the persisted clear-fence semantics) while projecting every step
// into the closed TLA state vocabulary. The reference timeline model used to mirror the
// client contract lives in causal_model_test.go. The modeled transcript, connection and
// optimistic-send transitions mirror the TLA action definitions exactly, as the other formal
// trace harnesses do.
//
// When PERSONA_CHAT_TIMELINE_TRACE_DIR is set, each scenario writes one JSONL stream there.
// When PERSONA_CHAT_TIMELINE_GRAPH_DOT is set, the test additionally runs
// spec/formal/harness/trace_validator.py --tamper-selftest against that fresh TLC graph.
// Ordinary `go test` writes nothing and still asserts every modeled safety invariant.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	formalTraceEnvDir   = "PERSONA_CHAT_TIMELINE_TRACE_DIR"
	formalTraceEnvGraph = "PERSONA_CHAT_TIMELINE_GRAPH_DOT"
)

type formalTraceState struct {
	Origin       string   `json:"origin"`
	Skew         int      `json:"skew"`
	ReceivedFeed []string `json:"receivedFeed"`
	Floor        int      `json:"floor"`
	Accepted     bool     `json:"accepted"`
	VisibleItems []string `json:"visibleItems"`
	Optimistic   bool     `json:"optimistic"`
	Rendered     []string `json:"rendered"`
	Settled      []string `json:"settled"`
	MissedItems  []string `json:"missedItems"`
	Resolved     []string `json:"resolved"`
	Rewritten    bool     `json:"rewritten"`
	MissedFeed   []string `json:"missedFeed"`
	InboxFeed    []string `json:"inboxFeed"`
	InboxItems   []string `json:"inboxItems"`
	Connected    bool     `json:"connected"`
}

type formalTraceRow struct {
	Scenario string           `json:"scenario"`
	Seq      int              `json:"seq"`
	Actions  []string         `json:"actions"`
	State    formalTraceState `json:"state"`
}

type formalTraceRecorder struct {
	scenario string
	rows     []formalTraceRow
}

func (r *formalTraceRecorder) record(actions []string, state formalTraceState) {
	if actions == nil {
		actions = []string{}
	}
	r.rows = append(r.rows, formalTraceRow{Scenario: r.scenario, Seq: len(r.rows), Actions: actions, State: state})
}

func (r *formalTraceRecorder) write(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b strings.Builder
	for _, row := range r.rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return os.WriteFile(filepath.Join(dir, r.scenario+".jsonl"), []byte(b.String()), 0o600)
}

type formalDriver struct {
	ctx         context.Context
	skew        int
	origin      string
	connected   bool
	inboxFeed   map[string]bool
	missedFeed  map[string]bool
	received    map[string]bool
	inboxItems  map[string]bool
	missedItems map[string]bool
	visible     map[string]bool
	resolved    map[string]bool
	settled     map[string]bool
	floor       int
	optimistic  bool
	accepted    bool
	rewritten   bool
	rendered    []string
	lastSeq     int64
	items       map[string]item
	cards       map[string]card
	rec         *formalTraceRecorder
}

func newFormalDriver(t *testing.T, scenario string, skew int) *formalDriver {
	t.Helper()
	d := &formalDriver{
		ctx: t.Context(), skew: skew, origin: "fresh", connected: true,
		inboxFeed: map[string]bool{}, missedFeed: map[string]bool{}, received: map[string]bool{},
		inboxItems: map[string]bool{}, missedItems: map[string]bool{}, visible: map[string]bool{},
		resolved: map[string]bool{}, settled: map[string]bool{},
		items: formalItems(skew), cards: map[string]card{},
		rec: &formalTraceRecorder{scenario: scenario},
	}
	d.record(nil)
	return d
}

func formalAt(ms int) time.Time { return time.Unix(0, int64(ms)*1_000_000) }

func formalItems(skew int) map[string]item {
	return map[string]item{
		"u1": {ID: "u1", Role: "user", Turn: 1, At: formalAt(2 + skew)},
		"a1": {ID: "a1", Role: "assistant", Turn: 1, At: formalAt(3 + skew)},
		"u2": {ID: "u2", Role: "user", Turn: 2, At: formalAt(4 + skew)},
	}
}

type traceAllocator struct{ d *formalDriver }

func (a traceAllocator) NextFeedCausal(_ context.Context, _ string) (int64, int64, error) {
	seq := NextCausalSeq(a.d.lastSeq, InclusiveClearFloor(nil))
	a.d.lastSeq = seq
	return seq, 1, nil
}

func (d *formalDriver) card(id string) card {
	if c, ok := d.cards[id]; ok {
		return c
	}
	// HubEmitsFeed allocates the server causal anchor through production ResolveWrite:
	// f1 is a notice whose owner_item_id proves its anchor; f2 is unanchored.
	item := assistantwire.FeedItem{ID: id, Conversation: "conv", Kind: "receipt", At: formalAt(3)}
	if id == "f1" {
		item.Kind = assistantwire.FeedNotice
		item.At = formalAt(2)
		item.Body = json.RawMessage(`{"owner_item_id":"u1","text":"anchored"}`)
	}
	resolved, err := ResolveWrite(d.ctx, item.Kind, item, traceAllocator{d})
	if err != nil {
		panic(fmt.Sprintf("ResolveWrite(%s): %v", id, err))
	}
	c := card{ID: id, TurnID: string(resolved.TurnID), AfterItemID: string(resolved.AfterItemID),
		CausalSeq: resolved.CausalSeq, CausalEpoch: resolved.CausalEpoch, At: item.At}
	d.cards[id] = c
	return c
}

func (d *formalDriver) visibleMap() map[string]item {
	out := make(map[string]item, len(d.items))
	for id, it := range d.items {
		if d.visible[id] {
			out[id] = it
		}
	}
	return out
}

func (d *formalDriver) itemsSlice() []item {
	out := make([]item, 0, len(d.visible))
	for id := range d.visible {
		out = append(out, d.items[id])
	}
	return out
}

func (d *formalDriver) cardsSlice(ids map[string]bool) []card {
	out := make([]card, 0, len(ids))
	for id := range ids {
		out = append(out, d.card(id))
	}
	return out
}

func sorted(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (d *formalDriver) state() formalTraceState {
	rendered := slices.Clone(d.rendered)
	if rendered == nil {
		rendered = []string{}
	}
	return formalTraceState{
		Origin: d.origin, Skew: d.skew,
		ReceivedFeed: sorted(d.received), Floor: d.floor, Accepted: d.accepted,
		VisibleItems: sorted(d.visible), Optimistic: d.optimistic, Rendered: rendered,
		Settled: sorted(d.settled), MissedItems: sorted(d.missedItems), Resolved: sorted(d.resolved),
		Rewritten: d.rewritten, MissedFeed: sorted(d.missedFeed), InboxFeed: sorted(d.inboxFeed),
		InboxItems: sorted(d.inboxItems), Connected: d.connected,
	}
}

func (d *formalDriver) record(actions []string) {
	if len(actions) > 0 {
		d.rendered = nil // every modeled state change invalidates the projection
	}
	d.checkInvariants()
	d.rec.record(actions, d.state())
}

func (d *formalDriver) checkInvariants() {
	// NoUnanchoredCardFlash: only resolved or settled cards render.
	for _, id := range d.rendered {
		if c, ok := d.cards[id]; ok {
			if !d.resolved[id] && !d.settled[id] {
				panic(fmt.Sprintf("NoUnanchoredCardFlash violated: rendered unresolved card %s (%+v)", id, c))
			}
		}
	}
	// UniqueInlineIds and optimistic/echo exclusion.
	seen := map[string]bool{}
	for _, id := range d.rendered {
		if seen[id] {
			panic("UniqueInlineIds violated: duplicate " + id)
		}
		seen[id] = true
	}
	if d.optimistic && seen["u2"] {
		panic("UniqueInlineIds violated: optimistic bubble with echo")
	}
	if d.optimistic && seen["opt"] && d.visible["u2"] {
		panic("UniqueInlineIds violated: duplicate optimistic id")
	}
	// ClearFloorHonored for rendered entries, visible items and received cards.
	vis := d.visibleMap()
	for _, id := range d.rendered {
		if it, ok := d.items[id]; ok {
			if EffectiveItemSeq(it) < int64(d.floor) {
				panic(fmt.Sprintf("ClearFloorHonored violated: item %s below floor %d", id, d.floor))
			}
		} else if strings.HasPrefix(id, "f") {
			c := d.cards[id]
			if EffectiveCardSeq(c, vis, d.resolved[id], d.settled[id]) < int64(d.floor) {
				panic(fmt.Sprintf("ClearFloorHonored violated: card %s below floor %d", id, d.floor))
			}
		} else if id == "opt" && 2 < d.floor {
			panic(fmt.Sprintf("ClearFloorHonored violated: opt below floor %d", d.floor))
		}
	}
	for id := range d.visible {
		if EffectiveItemSeq(d.items[id]) < int64(d.floor) {
			panic(fmt.Sprintf("ClearFloorHonored violated: visible item %s below floor %d", id, d.floor))
		}
	}
	for id := range d.received {
		c := d.card(id)
		if EffectiveCardSeq(c, vis, d.resolved[id], d.settled[id]) < int64(d.floor) {
			panic(fmt.Sprintf("ClearFloorHonored violated: received card %s below floor %d", id, d.floor))
		}
	}
	// NoCardBeforeCausalTurn: an anchored resolved card renders after its anchor and before the next user item.
	for id := range d.resolved {
		c := d.card(id)
		if c.AfterItemID == "" || !slices.Contains(d.rendered, id) || !slices.Contains(d.rendered, c.AfterItemID) {
			continue
		}
		anchorPos := slices.Index(d.rendered, c.AfterItemID)
		cardPos := slices.Index(d.rendered, id)
		if anchorPos >= cardPos {
			panic(fmt.Sprintf("NoCardBeforeCausalTurn violated: card %s before anchor %s in %v", id, c.AfterItemID, d.rendered))
		}
		if c.AfterItemID == "u1" && slices.Contains(d.rendered, "u2") && cardPos >= slices.Index(d.rendered, "u2") {
			panic(fmt.Sprintf("NoCardBeforeCausalTurn violated: f1 after u2 in %v", d.rendered))
		}
	}
	// MonotonicPlacement: a settled fallback card follows every visible user item.
	for id := range d.settled {
		if !slices.Contains(d.rendered, id) {
			continue
		}
		pos := slices.Index(d.rendered, id)
		for uid := range d.visible {
			if d.items[uid].Role != "user" || !slices.Contains(d.rendered, uid) {
				continue
			}
			if slices.Index(d.rendered, uid) >= pos {
				panic(fmt.Sprintf("MonotonicPlacement violated: settled card %s before user %s in %v", id, uid, d.rendered))
			}
		}
	}
	// resolved and settled must be disjoint and subset of received.
	for id := range d.resolved {
		if d.settled[id] || !d.received[id] {
			panic(fmt.Sprintf("TypeOK violated: resolved %s settled=%v received=%v", id, d.settled[id], d.received[id]))
		}
	}
	for id := range d.settled {
		if !d.received[id] {
			panic(fmt.Sprintf("TypeOK violated: settled %s not received", id))
		}
	}
}

// ---- modeled actions ----

func (d *formalDriver) Disconnect() {
	d.connected = false
	d.origin = "offline"
	d.inboxFeed = map[string]bool{}
	d.inboxItems = map[string]bool{}
	d.record([]string{"Disconnect"})
}

func (d *formalDriver) Reconnect() {
	d.connected = true
	d.origin = "reconnected"
	d.record([]string{"Reconnect"})
}

func (d *formalDriver) HubEmitsFeed(id string) {
	if d.connected {
		d.inboxFeed[id] = true
	} else {
		d.missedFeed[id] = true
	}
	_ = d.card(id)
	d.record([]string{"HubEmitsFeed"})
}

func (d *formalDriver) DeliverWsFeed(id string) {
	delete(d.inboxFeed, id)
	c := d.card(id)
	vis := d.visibleMap()
	if EffectiveCardSeq(c, vis, d.resolved[id], d.settled[id]) >= int64(d.floor) {
		d.received[id] = true
	}
	d.record([]string{"DeliverWsFeed"})
}

func (d *formalDriver) NodeEmitsUserItem(id string) {
	if id != "u1" {
		panic("modeled NodeEmitsUserItem only emits u1")
	}
	if d.connected {
		d.inboxItems[id] = true
	} else {
		d.missedItems[id] = true
	}
	d.record([]string{"NodeEmitsUserItem"})
}

func (d *formalDriver) NodeEmitsAssistantItem(id string) {
	if id != "a1" {
		panic("modeled NodeEmitsAssistantItem only emits a1")
	}
	if d.connected {
		d.inboxItems[id] = true
	} else {
		d.missedItems[id] = true
	}
	d.record([]string{"NodeEmitsAssistantItem"})
}

func (d *formalDriver) DeliverWsItem(id string) {
	delete(d.inboxItems, id)
	if EffectiveItemSeq(d.items[id]) >= int64(d.floor) {
		d.visible[id] = true
	}
	d.record([]string{"DeliverWsItem"})
}

func (d *formalDriver) PrependTranscriptPage() {
	for _, id := range []string{"u1", "a1"} {
		if !d.visible[id] && !d.inboxItems[id] && !d.missedItems[id] && EffectiveItemSeq(d.items[id]) >= int64(d.floor) {
			d.visible[id] = true
		}
	}
	d.record([]string{"PrependTranscriptPage"})
}

func (d *formalDriver) PrependFeedPage() {
	c := d.card("f1")
	if len(d.visible) > 0 && !d.received["f1"] && !d.inboxFeed["f1"] && !d.missedFeed["f1"] &&
		EffectiveCardSeq(c, d.visibleMap(), d.resolved["f1"], d.settled["f1"]) >= int64(d.floor) {
		d.received["f1"] = true
	}
	d.record([]string{"PrependFeedPage"})
}

func (d *formalDriver) CatchUpFeed() {
	d.origin = "caught_up_feed"
	for id := range d.missedFeed {
		d.inboxFeed[id] = true
	}
	d.missedFeed = map[string]bool{}
	d.record([]string{"CatchUpFeed"})
}

func (d *formalDriver) CatchUpItems() {
	d.origin = "caught_up_items"
	for id := range d.missedItems {
		d.inboxItems[id] = true
	}
	d.missedItems = map[string]bool{}
	d.record([]string{"CatchUpItems"})
}

func (d *formalDriver) DeliverOptimisticBubble() {
	d.optimistic = true
	d.record([]string{"DeliverOptimisticBubble"})
}

func (d *formalDriver) UserSendAccepted() {
	d.accepted = true
	d.record([]string{"UserSendAccepted"})
}

func (d *formalDriver) EchoUserItem() {
	d.visible["u2"] = true
	d.optimistic = false
	d.accepted = false
	d.record([]string{"EchoUserItem"})
}

func (d *formalDriver) ResolveAnchor(id string) {
	c := d.card(id)
	if c.AfterItemID != "" && d.visible[c.AfterItemID] && d.received[id] && !d.resolved[id] && !d.settled[id] {
		d.resolved[id] = true
	}
	d.record([]string{"ResolveAnchor"})
}

func (d *formalDriver) SettleFallback(id string) {
	if d.received[id] && !d.resolved[id] && !d.settled[id] {
		d.settled[id] = true
	}
	d.record([]string{"SettleFallback"})
}

func (d *formalDriver) ClearFloor(wireExclusive int) {
	inclusive := InclusiveClearFloor(&wireExclusive)
	floor := int(inclusive)
	// Production server clear fence: the committed clear advances the causal epoch and
	// records the highest pre-clear feed causal sequence. Verify every pre-clear U7 card is
	// dropped by the real production filter even when its own sequence is above the wire floor.
	var maxSeq, maxEpoch int64
	wireCards := make([]assistantwire.FeedItem, 0, len(d.received))
	for id := range d.received {
		c := d.card(id)
		maxSeq, maxEpoch = max(maxSeq, c.CausalSeq), max(maxEpoch, c.CausalEpoch)
		wireCards = append(wireCards, NormalizeFeedItem(assistantwire.FeedItem{
			ID: c.ID, TurnID: assistantwire.FeedTurnID(c.TurnID), AfterItemID: assistantwire.FeedAnchorItemID(c.AfterItemID),
			CausalSeq: c.CausalSeq, CausalEpoch: c.CausalEpoch, At: c.At,
		}))
	}
	if kept := FilterAfterClearFence(wireCards, maxEpoch+1, maxSeq); len(kept) != 0 {
		panic(fmt.Sprintf("production clear fence kept pre-clear cards: %+v", kept))
	}
	vis := d.visibleMap()
	resolved, settled := cloneBool(d.resolved), cloneBool(d.settled)
	// TLA filters inbox/missed sets using the pre-clip effective sequence.
	cardKeep := map[string]bool{}
	for id := range d.inboxFeed {
		cardKeep[id] = EffectiveCardSeq(d.card(id), vis, resolved[id], settled[id]) >= inclusive
	}
	for id := range d.missedFeed {
		cardKeep[id] = EffectiveCardSeq(d.card(id), vis, resolved[id], settled[id]) >= inclusive
	}
	itemKeep := map[string]bool{}
	for id := range d.inboxItems {
		itemKeep[id] = EffectiveItemSeq(d.items[id]) >= inclusive
	}
	for id := range d.missedItems {
		itemKeep[id] = EffectiveItemSeq(d.items[id]) >= inclusive
	}
	items, cards, kr, ks := ClipClearFloor(d.itemsSlice(), d.cardsSlice(d.received), resolved, settled, inclusive)
	d.visible = map[string]bool{}
	for _, it := range items {
		d.visible[it.ID] = true
	}
	d.received = map[string]bool{}
	for _, c := range cards {
		d.received[c.ID] = true
	}
	d.resolved, d.settled = kr, ks
	d.inboxFeed = filterBy(d.inboxFeed, cardKeep)
	d.missedFeed = filterBy(d.missedFeed, cardKeep)
	d.inboxItems = filterBy(d.inboxItems, itemKeep)
	d.missedItems = filterBy(d.missedItems, itemKeep)
	d.floor = floor
	d.record([]string{"ClearFloor"})
}

func cloneBool(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		if v {
			out[k] = true
		}
	}
	return out
}

func filterBy(in map[string]bool, keep map[string]bool) map[string]bool {
	out := map[string]bool{}
	for id, v := range in {
		if v && keep[id] {
			out[id] = true
		}
	}
	return out
}

func (d *formalDriver) BranchRewind(toTurn int) {
	vis := d.visibleMap()
	resolved, settled := cloneBool(d.resolved), cloneBool(d.settled)
	removedItems := map[string]bool{}
	for id, it := range d.items {
		if d.visible[id] && EffectiveItemSeq(it) > int64(toTurn) {
			removedItems[id] = true
		}
	}
	removedTurns := cloneBool(removedItems)
	for id := range d.inboxItems {
		if EffectiveItemSeq(d.items[id]) > int64(toTurn) {
			delete(d.inboxItems, id)
		}
	}
	for id := range d.missedItems {
		if EffectiveItemSeq(d.items[id]) > int64(toTurn) {
			delete(d.missedItems, id)
		}
	}
	for _, set := range []map[string]bool{d.inboxFeed, d.missedFeed} {
		for id := range set {
			c := d.card(id)
			modelRetract := retracts(c, removedItems, removedTurns)
			prodRetract := Retracts(assistantwire.FeedItem{ID: c.ID, TurnID: assistantwire.FeedTurnID(c.TurnID),
				AfterItemID: assistantwire.FeedAnchorItemID(c.AfterItemID), CausalSeq: c.CausalSeq, CausalEpoch: c.CausalEpoch, At: c.At},
				removedItems, removedTurns)
			if modelRetract != prodRetract {
				panic(fmt.Sprintf("production Retracts(%s)=%v != model %v", id, prodRetract, modelRetract))
			}
			if modelRetract || EffectiveCardSeq(c, vis, resolved[id], settled[id]) > int64(toTurn) {
				delete(set, id)
			}
		}
	}
	rr := BranchRewind(d.itemsSlice(), d.cardsSlice(d.received), resolved, settled, int64(toTurn), int64(d.floor), nil, nil, true)
	d.visible = map[string]bool{}
	for _, it := range rr.Items {
		d.visible[it.ID] = true
	}
	d.received = map[string]bool{}
	for _, c := range rr.Cards {
		d.received[c.ID] = true
	}
	d.resolved, d.settled = rr.Resolved, rr.Settled
	d.optimistic = false
	d.accepted = false
	d.rewritten = true
	d.record([]string{"BranchRewind"})
}

func (d *formalDriver) RenderTimeline() {
	type renderedEntry struct {
		seq  int64
		role string
		at   time.Time
		id   string
	}
	vis := d.visibleMap()
	entries := make([]renderedEntry, 0, len(d.visible)+len(d.received)+1)
	for id := range d.visible {
		it := d.items[id]
		if EffectiveItemSeq(it) < int64(d.floor) {
			continue
		}
		entries = append(entries, renderedEntry{seq: EffectiveItemSeq(it), role: it.Role, at: it.At, id: id})
	}
	for id := range d.received {
		if !d.resolved[id] && !d.settled[id] {
			continue
		}
		c := d.card(id)
		seq := EffectiveCardSeq(c, vis, d.resolved[id], d.settled[id])
		if seq < int64(d.floor) {
			continue
		}
		entries = append(entries, renderedEntry{seq: seq, role: "card", at: c.At, id: id})
	}
	if d.optimistic {
		if 2 < d.floor {
			panic("optimistic bubble below clear floor")
		}
		entries = append(entries, renderedEntry{seq: 2, role: "user", at: formalAt(4 + d.skew), id: "opt"})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return Less(entries[i].seq, entries[i].role, entries[i].at, entries[i].id,
			entries[j].seq, entries[j].role, entries[j].at, entries[j].id)
	})
	rendered := make([]string, 0, len(entries))
	for _, e := range entries {
		rendered = append(rendered, e.id)
	}
	d.rendered = rendered
	d.rec.record([]string{"RenderTimeline"}, d.state())
	d.checkInvariants()
}

// ---- scenarios ----

type formalScenario struct {
	name   string
	skew   int
	expect []string
	run    func(d *formalDriver)
}

func formalScenarios() []formalScenario {
	return []formalScenario{
		{
			name: "server_causal_precedence_hub_skew", skew: 1, expect: []string{"u1", "f1"},
			run: func(d *formalDriver) {
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("u1")
				d.HubEmitsFeed("f1")
				d.DeliverWsFeed("f1")
				d.RenderTimeline()
				d.ResolveAnchor("f1")
				d.RenderTimeline()
			},
		},
		{
			name: "server_anchor_out_of_window_history_prepend", skew: 0, expect: []string{"u1", "a1", "f1", "u2"},
			run: func(d *formalDriver) {
				d.DeliverOptimisticBubble()
				d.UserSendAccepted()
				d.EchoUserItem()
				d.HubEmitsFeed("f1")
				d.DeliverWsFeed("f1")
				d.RenderTimeline()
				d.PrependTranscriptPage()
				d.RenderTimeline()
				d.ResolveAnchor("f1")
				d.RenderTimeline()
			},
		},
		{
			name: "server_prepend_feed_page_resolves_anchor", skew: 0, expect: []string{"u1", "f1"},
			run: func(d *formalDriver) {
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("u1")
				d.PrependFeedPage()
				d.ResolveAnchor("f1")
				d.RenderTimeline()
			},
		},
		{
			name: "server_unanchored_hold_then_settle_fallback", skew: -1, expect: []string{"u1", "f2"},
			run: func(d *formalDriver) {
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("u1")
				d.HubEmitsFeed("f2")
				d.DeliverWsFeed("f2")
				d.RenderTimeline()
				d.SettleFallback("f2")
				d.RenderTimeline()
			},
		},
		{
			name: "server_optimistic_send_echo_reconcile", skew: 0, expect: []string{"u2"},
			run: func(d *formalDriver) {
				d.DeliverOptimisticBubble()
				d.RenderTimeline()
				d.UserSendAccepted()
				d.EchoUserItem()
				d.RenderTimeline()
			},
		},
		{
			name: "server_reconnect_catchup_convergence", skew: 1, expect: []string{"u1", "f1"},
			run: func(d *formalDriver) {
				d.Disconnect()
				d.HubEmitsFeed("f1")
				d.NodeEmitsUserItem("u1")
				d.Reconnect()
				d.CatchUpFeed()
				d.CatchUpItems()
				d.DeliverWsFeed("f1")
				d.DeliverWsItem("u1")
				d.RenderTimeline()
				d.ResolveAnchor("f1")
				d.RenderTimeline()
			},
		},
		{
			name: "server_clear_floor_drops_older", skew: 0, expect: []string{"u2"},
			run: func(d *formalDriver) {
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("u1")
				d.HubEmitsFeed("f1")
				d.DeliverWsFeed("f1")
				d.ResolveAnchor("f1")
				d.DeliverOptimisticBubble()
				d.UserSendAccepted()
				d.EchoUserItem()
				d.RenderTimeline()
				d.ClearFloor(1) // exclusive wire clear_floor_seq 1 -> inclusive floor 2
				d.RenderTimeline()
			},
		},
		{
			name: "server_branch_rewind_atomic", skew: -1, expect: []string{"u1", "f1"},
			run: func(d *formalDriver) {
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("u1")
				d.HubEmitsFeed("f1")
				d.DeliverWsFeed("f1")
				d.ResolveAnchor("f1")
				d.DeliverOptimisticBubble()
				d.UserSendAccepted()
				d.EchoUserItem()
				d.RenderTimeline()
				d.BranchRewind(1)
				d.RenderTimeline()
			},
		},
		{
			name: "server_ws_out_of_order_converged", skew: 0, expect: []string{"u1", "a1"},
			run: func(d *formalDriver) {
				d.NodeEmitsAssistantItem("a1")
				d.NodeEmitsUserItem("u1")
				d.DeliverWsItem("a1")
				d.DeliverWsItem("u1")
				d.RenderTimeline()
			},
		},
	}
}

func runFormalScenarios(t *testing.T, dir string) {
	t.Helper()
	for _, sc := range formalScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			d := newFormalDriver(t, sc.name, sc.skew)
			sc.run(d)
			if !slices.Equal(d.rendered, sc.expect) {
				t.Fatalf("final rendered = %v, want %v", d.rendered, sc.expect)
			}
			for i, row := range d.rec.rows {
				if row.Seq != i || row.Scenario != sc.name {
					t.Fatalf("bad checkpoint numbering: %+v", row)
				}
			}
			if err := d.rec.write(dir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
}

func TestFormalTraceChatTimelineU7(t *testing.T) {
	runFormalScenarios(t, strings.TrimSpace(os.Getenv(formalTraceEnvDir)))
}

func TestFormalTraceChatTimelineU7Validator(t *testing.T) {
	graph := strings.TrimSpace(os.Getenv(formalTraceEnvGraph))
	if graph == "" {
		t.Log("PERSONA_CHAT_TIMELINE_GRAPH_DOT unset: run with a fresh TLC graph to validate emitted JSONL traces")
		return
	}
	dir := t.TempDir()
	runFormalScenarios(t, dir)
	report := filepath.Join(dir, "trace-report.json")
	validator := filepath.Join(repoRoot(t), "spec", "formal", "harness", "trace_validator.py")
	cmd := exec.Command("python3", "-I", "-B", validator, graph, "--trace-dir", dir, "--tamper-selftest", "--json", report)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("trace_validator.py failed: %v\n%s", err, out)
	}
	t.Logf("trace_validator.py: %s", strings.TrimSpace(string(out)))
}
