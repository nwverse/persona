package agy

import (
	"bytes"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// This file holds the Antigravity pane history pager, the step rule of its watch
// and the reconciliation of a pane look. Every function here is handed what it
// decides on: the node root reads the pane book, the transcript and the echo
// log, and sends what a plan says.

// PanePageUses attaches out-of-band tool views onto history pages.
type PanePageUses interface {
	AttachUses(id string, items []proto.Item, allowBind bool, uses map[string]proto.Item) bool
	AttachUsesLazy(id string, items []proto.Item, allowBind bool, uses func() map[string]proto.Item) bool
}

// panePage is the typed result of an agy history page before the node wraps
// it in a span payload (untyped maps stay in the node root package). Result
// carries the user-input index replies, which are returned verbatim.
type panePage struct {
	Result     any
	Items      []proto.Item
	TurnOrigin *proto.TurnOrigin
	Span       transcript.Span
	Continues  bool
	More       *bool
	HasMore    *bool
	MoreAfter  *bool
}

// PanePage aliases the typed history-page result.
type PanePage = panePage

// panePageParams carries the session.items parameters the history pager reads.
type panePageParams struct {
	ItemID            string   `json:"item_id"`
	History           string   `json:"history,omitempty"`
	SinceSeq          int      `json:"since_seq"`
	BeforeSeq         int      `json:"before_seq"`
	AfterSeq          *int     `json:"after_seq"`
	Limit             int      `json:"limit"`
	Turns             int      `json:"turns"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs    []string `json:"starred_item_ids,omitempty"`
	FoldWork          bool     `json:"fold_work"`
}

// PanePageParams aliases the history pager request parameters; the node root
// keeps the same name via its own alias and the identical JSON tags.
type PanePageParams = panePageParams

// PaneWatchState is what one watch has sent: the history and the highest
// sequence of it, the step hashes at or below that, and the evidence of the file
// last read. ClientHistory is the history the subscriber said it has. The zero
// state has sent nothing.
type PaneWatchState = paneWatchState

type paneWatchState struct {
	ClientHistory string
	Since         int
	History       string
	Conversation  string
	File          *agytranscript.PaneFiles
	StepHashes    map[int][32]byte
}

// PaneNotice is a pane's history while its conversation is not known: one
// notice, in the node's own language like its other lines (one watch serves
// every client of the session); the hub says it in each client's
// (transcript_text.go).
func PaneNotice(id string) agytranscript.AgyHistory {
	return *agytranscript.NewAgyHistory().SetToken("agy-pane:" + id).SetSeq(1).SetItems([]proto.Item{{
		ID: "agy#0", Seq: 1, Role: "system", Kind: "notice", Text: i18n.T(i18n.Default, "node-engine.agy_pane_integration"), TS: time.Now().UTC(),
	}})
}

// PaneLightItems strips heavy fields from items for wire pages.
func PaneLightItems(items []proto.Item) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		out = append(out, transcript.LightItem(it))
	}
	return out
}

// PaneCopyStepHashes keeps only hashes at or below maxSeq.
func PaneCopyStepHashes(src map[int][32]byte, maxSeq int) map[int][32]byte {
	if len(src) == 0 {
		return nil
	}
	hashes := make(map[int][32]byte, len(src))
	for seq, sum := range src {
		if seq <= maxSeq {
			hashes[seq] = sum
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	return hashes
}

// PaneHistoryWithOutputFullSizes fills in a tool result's full output size
// from the brain's output.txt files when the transcript did not carry it.
func PaneHistoryWithOutputFullSizes(h agytranscript.AgyHistory, root *os.Root, items []proto.Item) {
	if root == nil || len(h.Outputs()) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != proto.KindToolResult {
			continue
		}
		step, ok := h.Outputs()[it.ID]
		if !ok {
			continue
		}
		path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
		if info, err := root.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if size := int(info.Size()); size > it.FullSize {
				it.FullSize = size
			}
		}
	}
}

// PaneHistoryAfter returns the page after since, capped to whole native steps.
func PaneHistoryAfter(h agytranscript.AgyHistory, since int) (items []proto.Item, span transcript.Span, more bool) {
	items = h.Items()[panebind.After(h.Items(), since):]
	span = transcript.Span{History: h.Token(), From: since, To: max(since, h.Seq())}
	if len(items) > 500 {
		// Keep every item from the same native step on the same page.
		end := panebind.After(items, items[499].Seq)
		more = end < len(items)
		items = items[:end]
		if more {
			span.To = items[end-1].Seq
		}
	}
	return PaneLightItems(items), span, more
}

// PaneHistoryToolUses maps tool use ids to their items for lazy view attach.
func PaneHistoryToolUses(h agytranscript.AgyHistory) map[string]proto.Item {
	var uses map[string]proto.Item
	for _, it := range h.Items() {
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			if uses == nil {
				uses = map[string]proto.Item{}
			}
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

// PaneHistoryPage runs the session.items pager for an agy history. The node
// shim assembles the returned typed page into its untyped wire payload.
func PaneHistoryPage(uses PanePageUses, h agytranscript.AgyHistory, root *os.Root, p panePageParams, id string) panePage {
	if p.UserInputs {
		items := h.Items()
		if p.BeforeSeq > 0 {
			items = items[:panebind.Index(items, p.BeforeSeq)]
		}
		if p.Highlights {
			inputs := transcript.UserInputPositionsWithHighlights(items, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs)
			return panePage{Result: proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}}
		}
		if p.MetaOnly {
			var compact transcript.CompactInputIndex
			compact.Add(items)
			return panePage{Result: compact.Index(h.Token())}
		}
		inputs := transcript.UserInputPositions(items)
		return panePage{Result: proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}}
	}
	items := h.Items()
	if p.ThroughSeq > 0 {
		from, to := panebind.Index(items, p.FromSeq), panebind.After(items, p.ThroughSeq)
		items = items[min(from, to):to]
		more := false
		if len(items) > 1000 {
			end := panebind.After(items, items[999].Seq)
			more = end < len(items)
			items = items[:end]
		}
		light := PaneLightItems(items)
		PaneHistoryWithOutputFullSizes(h, root, light)
		uses.AttachUses(id, light, false, nil)
		spanFrom := max(0, p.FromSeq-1)
		spanTo := min(h.Seq(), p.ThroughSeq)
		if more && len(items) > 0 {
			spanTo = items[len(items)-1].Seq
		} else if len(items) > 0 {
			spanTo = max(spanTo, items[len(items)-1].Seq)
		}
		if spanTo < spanFrom {
			spanFrom = spanTo
		}
		span := transcript.Span{History: h.Token(), From: spanFrom, To: spanTo}
		morePtr := more
		return panePage{Items: light, Span: span, Continues: true, More: &morePtr}
	}
	if p.AfterSeq != nil {
		page, span, more := PaneHistoryAfter(h, *p.AfterSeq)
		PaneHistoryWithOutputFullSizes(h, root, page)
		uses.AttachUsesLazy(id, page, true, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
		hasMore := false
		moreAfter := more
		return panePage{Items: page, Span: span, Continues: true, HasMore: &hasMore, MoreAfter: &moreAfter}
	}
	span := transcript.Span{History: h.Token(), To: h.Seq()}
	if p.BeforeSeq > 0 {
		items = items[:panebind.Index(items, p.BeforeSeq)]
		span.To = 0
		if len(items) > 0 {
			span.To = items[len(items)-1].Seq
		}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 80
	}
	start := max(0, len(items)-min(limit, 500))
	if p.Turns > 0 {
		turns := min(p.Turns, 10)
		start = max(0, len(items)-2000)
		lastSeq := -1
		for i := len(items) - 1; i >= start; i-- {
			if panebind.UserInput(items[i]) && items[i].Seq != lastSeq {
				lastSeq = items[i].Seq
				turns--
				if turns == 0 {
					start = i
					break
				}
			}
		}
	}
	if start > 0 {
		start = panebind.Index(items, items[start].Seq)
	}
	items = PaneLightItems(items[start:])
	PaneHistoryWithOutputFullSizes(h, root, items)
	uses.AttachUsesLazy(id, items, p.BeforeSeq == 0, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
	if p.FoldWork && p.BeforeSeq == 0 {
		items = transcript.FoldWorkLatest(items)
	} else if p.FoldWork {
		items = transcript.FoldWork(items)
	}
	hasMore := start > 0
	var origin *proto.TurnOrigin
	if p.BeforeSeq == 0 && p.Turns > 0 {
		// The full mapped history proves the user/wake boundary, including a long tool turn.
		origin = transcript.ExtractTurnOrigin(h.Items(), true).WithoutMemoryInjections()
		if origin != nil {
			origin = origin.MapItems(func(items []proto.Item) []proto.Item {
				return proto.WithoutImageData(PaneLightItems(items))
			})
		}
	}
	return panePage{Items: items, TurnOrigin: origin, Span: span, HasMore: &hasMore}
}

// JudgePaneLook reconciles the conversations look found reported for a pane
// while ignoring built-in subagent conversation IDs reported via inherited
// HERDR_PANE_ID hooks (#13336, #32816). It returns the binding to settle, the
// conversation the pane then shows, and whether a contested settle is worth
// another look.
func JudgePaneLook(env panebind.Env, look panes.AgyLook) (next panes.AgyBinding, conversation string, retry bool) {
	bound := look.Bound()
	binding, conversation, retry := env.ReconcileReports(rawReports(look.Pair()),
		panebind.NewBinding(bound.Conversation(), bound.Verified(), rawReports(bound.VerifiedFor())), look.Cleared())
	verifiedFor := panes.NewAgyPair(binding.VerifiedFor().Herdr(), binding.VerifiedFor().Hook())
	return panes.NewAgyBinding(binding.Conversation(), binding.Verified(), verifiedFor), conversation, retry
}

func rawReports(p panes.AgyPair) panebind.RawReports {
	return panebind.NewRawReports(p.Herdr(), p.Hook())
}

func lightItemSize(it proto.Item) int { return sessionexec.ItemSize(transcript.LightItem(it)) }

// PaneWatchBatch is one session.items push of a watch and the state once it is
// sent.
type PaneWatchBatch struct {
	items []proto.Item
	span  transcript.Span
	next  PaneWatchState
}

// Items returns the light items to send; none is a history reset at the tip.
func (b PaneWatchBatch) Items() []proto.Item { return b.items }

// Span returns the range the batch covers.
func (b PaneWatchBatch) Span() transcript.Span { return b.span }

// Next returns the watch's state once the batch is sent.
func (b PaneWatchBatch) Next() PaneWatchState { return b.next }

// PaneWatchPlan is what one tick of a watch sends of a history.
type PaneWatchPlan struct {
	history agytranscript.AgyHistory
	start   PaneWatchState
	lead    *PaneWatchBatch
}

// PlanWatchTick compares a just-read history with what the watch has sent.
// baseline is the last observed baseline of the session, hasBaseline whether
// there is one: a first tick with a sequence of the client's goes by it.
func PlanWatchTick(h agytranscript.AgyHistory, conversation string, state PaneWatchState, baseline WatchBaseline, hasBaseline bool) PaneWatchPlan {
	initial := state.History == ""
	clientSince := initial && state.Since > 0
	hasBaseline = hasBaseline && clientSince
	if initial && state.Since == 0 {
		state.Since = h.Seq() // the first page is the subscriber's backlog
	}
	clientHistoryMismatch := initial && state.ClientHistory != "" && state.ClientHistory != h.Token()
	reset := !initial && state.History != h.Token() || state.Since > h.Seq() || clientHistoryMismatch ||
		hasBaseline && baseline.History != "" && baseline.History != h.Token()
	plan := PaneWatchPlan{history: h}
	switch {
	case reset:
		state.StepHashes = nil
		next := state
		next.Since, next.History = h.Seq(), h.Token()
		lead := PaneWatchBatch{items: []proto.Item{}, span: transcript.Span{History: h.Token(), From: h.Seq(), To: h.Seq()}, next: next}
		if !clientHistoryMismatch && state.Conversation == "" && conversation != "" && !hasBaseline &&
			panebind.CanInlineInitialBind(h.Items(), lightItemSize) {
			// First bind from the placeholder notice to a tiny brand-new conversation:
			// push its initial items once so echo-tagged first prompts land immediately.
			// Otherwise never replay the entire unfolded history from seq 0 over the watch
			// stream: a single lightweight history-reset span at the new tip makes subscribed
			// clients reload only the folded latest window on demand.
			lead.items, lead.span.From = PaneLightItems(h.Items()), 0
		}
		plan.lead = &lead
	case len(h.StepHashes()) > 0:
		if updated := watchUpdates(h, state, baseline, clientSince, hasBaseline); len(updated) > 0 {
			plan.lead = &PaneWatchBatch{items: PaneLightItems(updated), span: transcript.Span{History: h.Token(), From: state.Since, To: state.Since}, next: state}
		}
	}
	plan.start = state
	return plan
}

// watchUpdates are the items at or before the watch's sequence to send again: a
// step changed in place (such as a RUNNING one finishing with new content)
// neither bumps the history token nor resets the watcher.
func watchUpdates(h agytranscript.AgyHistory, state PaneWatchState, baseline WatchBaseline, clientSince, hasBaseline bool) []proto.Item {
	compare := state.StepHashes
	if clientSince {
		if !hasBaseline {
			// Cold watch rebuild with client since > 0 and no prior step-hash baseline
			// (for example after a node restart): push a bounded trailing turn at seq <= since
			// so any in-place completion written while unwatched is reconciled.
			return panebind.LastTurnItems(h.Items()[:panebind.After(h.Items(), state.Since)], lightItemSize)
		}
		compare = baseline.StepHashes
	}
	if len(compare) == 0 {
		return nil
	}
	var updated []proto.Item
	for _, it := range h.Items() {
		if it.Seq > state.Since {
			break
		}
		if sum, ok := h.StepHashes()[it.Seq]; ok {
			if prev, seen := compare[it.Seq]; !seen || prev != sum {
				updated = append(updated, it)
			}
		}
	}
	return updated
}

// Start returns the watch's state before anything of the plan is sent.
func (p PaneWatchPlan) Start() PaneWatchState { return p.start }

// Batches yields the pushes in order: a reset or the steps changed in place,
// then the pages written since, each built when it is asked for.
func (p PaneWatchPlan) Batches() iter.Seq[PaneWatchBatch] {
	return func(yield func(PaneWatchBatch) bool) {
		state := p.start
		if p.lead != nil {
			if !yield(*p.lead) {
				return
			}
			state = p.lead.next
		}
		for more := true; more && state.Since < p.history.Seq(); {
			var items []proto.Item
			var span transcript.Span
			items, span, more = PaneHistoryAfter(p.history, state.Since)
			state.Since, state.History = span.To, p.history.Token()
			if !yield(PaneWatchBatch{items: items, span: span, next: state}) {
				return
			}
		}
	}
}

// Done returns the watch's state once every batch is sent, for the conversation
// and the file evidence the history was read with.
func (p PaneWatchPlan) Done(sent PaneWatchState, conversation string, file *agytranscript.PaneFiles) PaneWatchState {
	sent.StepHashes = PaneCopyStepHashes(p.history.StepHashes(), sent.Since)
	sent.History, sent.File, sent.Conversation = p.history.Token(), file, conversation
	return sent
}

// ParentSubagents is what a parent conversation's transcript tells of the
// subagents it started or wrote to.
type ParentSubagents = parentSubagentsDTO

type parentSubagentsDTO struct {
	File      os.FileInfo
	Path      string
	HasInvoke bool
	Children  map[string]bool
}

// ParentSubagentsOf stats and reads the transcript of parent under the data
// directory dir for invoke_subagent, send_message and manage_subagents calls. A
// settled transcript that did not change answers from the cache.
func (l *Local) ParentSubagentsOf(dir, parent string) ParentSubagents {
	if dir == "" || parent == "" || !bgUUIDRe.MatchString(parent) {
		return ParentSubagents{}
	}
	root, err := agytranscript.Brain(dir, parent)
	if err != nil {
		return ParentSubagents{}
	}
	defer root.Close()

	rel := agytranscript.TranscriptPath
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		rel = agytranscript.FullTranscriptPath
		info, err = root.Stat(rel)
		if err != nil || !info.Mode().IsRegular() {
			return ParentSubagents{}
		}
	}

	key := filepath.Join(dir, parent)
	if cached, ok := l.parentSubagents(key); ok && cached.Path == rel && sameFile(info, cached.File) && time.Since(info.ModTime()) > time.Second {
		return cached
	}

	raw, err := root.ReadFile(rel)
	if err != nil {
		return ParentSubagents{}
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	entry := ParentSubagents{File: info, Path: rel}
	if bytes.Contains(raw, []byte("invoke_subagent")) || bytes.Contains(raw, []byte("send_message")) || bytes.Contains(raw, []byte("manage_subagents")) {
		found := agysubagent.Extract(parent, agysubagent.StepsFromTranscript(agytranscript.ParseStepsMeta(raw, parent)), agysubagent.ExternalReader(root), time.Time{})
		entry.HasInvoke, entry.Children = found.HasInvoke(), found.Children()
	}
	l.putParentSubagents(key, entry)
	return entry
}
