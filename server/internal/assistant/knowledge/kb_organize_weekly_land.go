package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The weekly round's end (kb_organize_weekly.go): the session's list read back and written. The list in the session's
// directory is what counts, read with file.chunk in chunks under its revision; the session's last message (session.items,
// and session.item for the whole of an answer the page cut at 48 KB) only has to say the same count. The list becomes
// interface calls, one topic's edits to a call: edits inside the round's topics, written; new groups and parents,
// written, or in the first round kept in one pending batch for the user; merges, only ever proposed. Every call is a
// dry run first, with the fingerprint the topic had when the inputs were made (a topic that changed since is given up,
// nothing of it written), once while collecting and again right before it is sent.

// organizeWeeklyCountLine is the answer's last line: the marker, a colon and the number of entries (in a code span or
// bold, as models write it).
var organizeWeeklyCountLine = regexp.MustCompile("(?m)^[\\s`*>]*" + organizeWeeklyMarker + "\\s*:\\s*(\\d+)[\\s`*]*$")

// errOrganizeListTooBig: the session's list is longer than a list of the round's limits can be.
var errOrganizeListTooBig = errors.New("the weekly list is too long")

// organizeWeeklyEntry is one entry of the session's list, as kb/organize_weekly.md shows it.
type organizeWeeklyEntry struct {
	Op     string   `json:"op"`
	Topic  string   `json:"topic,omitempty"`
	Slug   string   `json:"slug,omitempty"`
	Name   string   `json:"name,omitempty"`
	Note   string   `json:"note,omitempty"`
	Under  *string  `json:"under,omitempty"`
	IDs    []string `json:"ids,omitempty"`
	To     []string `json:"to,omitempty"`
	Path   []string `json:"path,omitempty"`
	From   string   `json:"from,omitempty"`
	Into   string   `json:"into,omitempty"`
	Review string   `json:"review,omitempty"`
	Why    string   `json:"why,omitempty"`
}

// organizeWeeklyCall is one interface call of a round's plan: a topic's edits (edit), a new group (group) or a merge
// proposal (merge, Topic into Into). Pending: it goes into the first round's pending batch. After: it names a group the
// round makes, so it is dry-run only when it is sent, after that group's call. Entries: the list's entries it carries.
type organizeWeeklyCall struct {
	Kind    string        `json:"kind"`
	Topic   string        `json:"topic"`
	Into    string        `json:"into,omitempty"`
	Pending bool          `json:"pending,omitempty"`
	After   bool          `json:"after,omitempty"`
	Edits   kb.TopicEdits `json:"edits"`
	Why     string        `json:"why,omitempty"`
	Entries int           `json:"entries"`
}

const (
	organizeCallEdit  = "edit"
	organizeCallGroup = "group"
	organizeCallMerge = "merge"
)

// Why the lane refuses an entry before anything is sent (organizeWeeklyTally.Reasons).
const (
	organizeRefuseOverLimit   = "over_limit"     // past the round's entries, or its merges
	organizeRefuseUnknown     = "unknown_topic"  // a topic the inputs did not have
	organizeRefuseNotInRound  = "not_in_round"   // an edit inside a topic that is not one of the round's
	organizeRefuseIncomplete  = "incomplete"     // a field it needs is missing
	organizeRefuseTwice       = "twice"          // a second parent for one topic, or a group made twice
	organizeRefuseUnsupported = "unsupported"    // an edit the interface has not (a topic's rename, deleting a topic, moving points across topics)
	organizeRefuseNotSame     = "not_same"       // a merge its review said is no merge
	organizeRefuseGrouping    = "grouping_waits" // a grouping of an earlier round still waits for the user
)

// organizeWeeklyCollect is the collecting step: the list and the answer's count, then the plan, every call dry-run.
// A list that changes while it is read is read again at the next step, a few times; one that is not there, does not
// read as a list, or whose count is not the answer's ends the round with nothing written.
func (c *Component) organizeWeeklyCollect(ctx context.Context, e *kb.Engine, r *kbOrganizeRuns) {
	run := r.weekly.Run
	raw, err := c.organizeWeeklyReadList(ctx, run)
	var re *rpc.Error
	switch {
	case err == nil:
	case errors.As(err, &re) && re.Code == "not_found":
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyNoList, "")
		return
	case errors.Is(err, errOrganizeListTooBig):
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyBadList, "")
		return
	default:
		if run.Tries++; run.Tries >= organizeWeeklyReadTries {
			c.host.Logf("kb: organize: the weekly list did not read: %v", err)
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyNoList, "")
			return
		}
		c.organizeWeeklySave(ctx, r)
		return
	}
	var list struct {
		Run string                `json:"run"`
		Ops []organizeWeeklyEntry `json:"ops"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list.Run != run.ID {
		c.host.Logf("kb: organize: the weekly list is not this round's list (%v)", err)
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyBadList, "")
		return
	}
	text, err := c.organizeWeeklyLastText(ctx, run)
	if err != nil {
		if run.Tries++; run.Tries >= organizeWeeklyReadTries {
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyMiscount, "")
			return
		}
		c.organizeWeeklySave(ctx, r)
		return
	}
	if n, ok := organizeWeeklyCountOf(text); !ok || n != len(list.Ops) {
		c.host.Logf("kb: organize: the weekly answer's count (%d, said %v) is not the list's %d entr(ies): nothing is written", n, ok, len(list.Ops))
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyMiscount, "")
		return
	}
	batches, err := e.AllTopicBatches()
	if err != nil {
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyBadList, "")
		return
	}
	run.Plan, run.Tally = organizeWeeklyPlan(list.Ops, run, organizeGroupingWaits(batches))
	kept := run.Plan[:0]
	for _, call := range run.Plan {
		if call.After { // it names a group of this round, which is not there before its call: checked when sent
			kept = append(kept, call)
			continue
		}
		if ok, stop := c.organizeWeeklySend(e, r, run, call, true); stop {
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyReadOnly, "")
			return
		} else if ok {
			kept = append(kept, call)
		}
	}
	run.Plan, run.Next = kept, 0
	r.weekly.Phase = organizeWeeklyApplying
	c.organizeWeeklySave(ctx, r)
}

// organizeWeeklyApply is the applying step: the plan's next calls, a slice a run; then the round is done. The state is
// stored after every pending call and every call that opened a batch, so a hub that stops mid-slice sends neither
// again (a direct call sent again is refused as stale: it changed its own topic); the rest at the slice's end.
func (c *Component) organizeWeeklyApply(ctx context.Context, e *kb.Engine, r *kbOrganizeRuns) {
	run := r.weekly.Run
	for n := 0; run.Next < len(run.Plan) && n < organizeWeeklySlice; n++ {
		call, batches := run.Plan[run.Next], run.Batch+"\x00"+run.Pending
		if _, stop := c.organizeWeeklySend(e, r, run, call, false); stop {
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyReadOnly, "")
			return
		}
		run.Next++
		if call.Pending || run.Batch+"\x00"+run.Pending != batches {
			c.organizeWeeklySave(ctx, r)
		}
	}
	if run.Next < len(run.Plan) {
		c.organizeWeeklySave(ctx, r)
		return
	}
	c.organizeWeeklyMarks(e, r)
	c.organizeWeeklyEnd(ctx, r, organizeWeeklyDone, "")
}

// organizeWeeklyMarks moves every topic's mark over what this round saw: the highest point number when the inputs were
// made (a point filed since is new to the next round), and the sum as the round left it. A group the pipeline made
// since is the round's own (none other makes one): seen as it is. Any other topic made since is new to the next round.
func (c *Component) organizeWeeklyMarks(e *kb.Engine, r *kbOrganizeRuns) {
	w, run := r.weekly, r.weekly.Run
	marks := map[string]organizeMark{}
	for _, t := range e.Store.Topics() {
		pts := e.Store.TopicPoints(t.Slug)
		m, ok := run.Max[t.Slug]
		if !ok && organizeHolder(t, "group") == kb.PipelineWriter {
			m, ok = organizeMax(pts), true
		}
		if ok {
			marks[t.Slug] = organizeMark{Max: m, Sum: organizeSum(t, pts)}
		}
	}
	w.Marks = marks
}

// organizeWeeklyReadList reads the round's list from its directory: its size and revision, then chunks under that
// revision (file_changed when it changes meanwhile).
func (c *Component) organizeWeeklyReadList(ctx context.Context, run *organizeRound) ([]byte, error) {
	path := organizeJoin(run.Dir, organizeWeeklyList)
	var head proto.FileChunk
	if err := c.organizeCall(ctx, run.Machine, organizeFileChunk, proto.FileChunkRequest{Path: path}, &head); err != nil {
		return nil, err
	}
	if head.Size > organizeWeeklyListMost {
		return nil, fmt.Errorf("%w: %d bytes, over %d", errOrganizeListTooBig, head.Size, organizeWeeklyListMost)
	}
	var out []byte
	for int64(len(out)) < head.Size {
		var chunk proto.FileChunk
		req := proto.FileChunkRequest{Path: path, Offset: int64(len(out)), Length: int(min(organizeWeeklyChunk, head.Size-int64(len(out)))), Revision: head.Revision}
		if err := c.organizeCall(ctx, run.Machine, organizeFileChunk, req, &chunk); err != nil {
			return nil, err
		}
		if len(chunk.Data) == 0 {
			return nil, errors.New("the list ended before its size")
		}
		out = append(out, chunk.Data...)
	}
	return out, nil
}

// organizeWeeklyLastText is the session's last answer: the last assistant text of its last turn, the whole of it
// (session.item) when the page cut it.
func (c *Component) organizeWeeklyLastText(ctx context.Context, run *organizeRound) (string, error) {
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.organizeCall(ctx, run.Machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": run.Session, "turns": 1, "lazy_images": true}, &page); err != nil {
		return "", err
	}
	for i := len(page.Items) - 1; i >= 0; i-- {
		it := page.Items[i]
		if it.Kind != proto.KindText || it.Role != "assistant" || strings.TrimSpace(it.Text) == "" {
			continue
		}
		if it.FullSize > 0 && it.ID != "" {
			var full proto.Item
			if err := c.organizeCall(ctx, run.Machine, organizeSessionItem, map[string]any{"session_id": run.Session, "item_id": it.ID}, &full); err != nil {
				return "", err
			}
			return full.Text, nil
		}
		return it.Text, nil
	}
	return "", nil
}

// organizeWeeklyCountOf is the count the answer's last count line says.
func organizeWeeklyCountOf(text string) (int, bool) {
	m := organizeWeeklyCountLine.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(m[len(m)-1][1])
	return n, err == nil
}

// organizeWeeklyPlan turns the list into calls, refusing (counted, with the reason) what cannot be one: past the
// round's limits, a topic the inputs did not have, an edit inside a topic not of the round, an edit the interface has
// not, a merge its review said is none, and while a grouping waits (groupingWaits), any new grouping. The calls: each
// round topic's edits (60 to a call), then the new groups, then the parents, then the merges; in the first round the
// groups and parents are pending.
func organizeWeeklyPlan(list []organizeWeeklyEntry, run *organizeRound, groupingWaits bool) ([]organizeWeeklyCall, organizeWeeklyTally) {
	t := organizeWeeklyTally{Listed: len(list), Reasons: map[string]int{}}
	refuse := func(why string) {
		t.Refused++
		t.Reasons[why]++
	}
	inRound := map[string]bool{}
	for _, s := range run.Topics {
		inRound[s] = true
	}
	known := func(slug string) bool { _, ok := run.Prints[slug]; return slug != "" && ok }
	why := func(s string) string { return organizeLine(s, 200) }
	edits := map[string]*organizeWeeklyCall{}
	var order []string
	var groups, parents, merges []organizeWeeklyCall
	made, parented := map[string]bool{}, map[string]bool{}
	taken, merged := 0, 0
	for _, en := range list {
		if taken >= run.Limits.Ops {
			refuse(organizeRefuseOverLimit)
			continue
		}
		switch en.Op {
		case "move_points", "rename_path", "fold_path":
			switch {
			case !known(en.Topic):
				refuse(organizeRefuseUnknown)
				continue
			case !inRound[en.Topic]:
				refuse(organizeRefuseNotInRound)
				continue
			case en.Op == "move_points" && len(en.IDs) == 0, en.Op != "move_points" && len(en.Path) == 0,
				en.Op == "rename_path" && strings.TrimSpace(en.Name) == "":
				refuse(organizeRefuseIncomplete)
				continue
			}
			call := edits[en.Topic]
			if call == nil {
				call = &organizeWeeklyCall{Kind: organizeCallEdit, Topic: en.Topic, Why: organizeWeeklyWhy}
				edits[en.Topic] = call
				order = append(order, en.Topic)
			}
			switch en.Op {
			case "move_points":
				ids := make([]kb.TopicPointID, len(en.IDs))
				for i, id := range en.IDs {
					ids[i] = kb.TopicPointID(id)
				}
				call.Edits.MovePoints = append(call.Edits.MovePoints, kb.TopicMove{IDs: ids, To: en.To})
			case "rename_path":
				call.Edits.RenamePath = append(call.Edits.RenamePath, kb.TopicRename{Path: en.Path, Name: strings.TrimSpace(en.Name)})
			default:
				call.Edits.FoldPath = append(call.Edits.FoldPath, kb.TopicFold{Path: en.Path})
			}
			call.Entries++
		case "new_group":
			switch {
			case groupingWaits:
				refuse(organizeRefuseGrouping)
				continue
			case en.Slug == "" || strings.TrimSpace(en.Name) == "":
				refuse(organizeRefuseIncomplete)
				continue
			case known(en.Slug) || made[en.Slug]:
				refuse(organizeRefuseTwice)
				continue
			}
			made[en.Slug] = true
			call := organizeWeeklyCall{Kind: organizeCallGroup, Topic: en.Slug, Pending: run.First, Why: why(en.Why), Entries: 1,
				Edits: kb.TopicEdits{NewGroup: &kb.TopicGroup{Name: strings.TrimSpace(en.Name), Note: organizeLine(en.Note, 200)}}}
			if en.Under != nil && *en.Under != "" {
				under := *en.Under
				call.Edits.Parent, call.After = &under, made[under]
			}
			groups = append(groups, call)
		case "attach":
			switch {
			case groupingWaits:
				refuse(organizeRefuseGrouping)
				continue
			case !known(en.Topic) || en.Under != nil && *en.Under != "" && !known(*en.Under) && !made[*en.Under]:
				refuse(organizeRefuseUnknown)
				continue
			case en.Under == nil:
				refuse(organizeRefuseIncomplete)
				continue
			case parented[en.Topic]:
				refuse(organizeRefuseTwice)
				continue
			}
			parented[en.Topic] = true
			under := *en.Under
			parents = append(parents, organizeWeeklyCall{Kind: organizeCallEdit, Topic: en.Topic, Pending: run.First, After: made[under],
				Why: why(en.Why), Entries: 1, Edits: kb.TopicEdits{Parent: &under}})
		case "merge":
			switch {
			case merged >= run.Limits.Merges:
				refuse(organizeRefuseOverLimit)
				continue
			case !known(en.From) || !known(en.Into):
				refuse(organizeRefuseUnknown)
				continue
			case en.Review == "not_same":
				refuse(organizeRefuseNotSame)
				continue
			}
			merged++
			w := why(en.Why)
			if en.Review != "same" { // unsure, or not said: the user decides, and is told
				w = strings.TrimSpace(w + " (review: unsure)")
			}
			merges = append(merges, organizeWeeklyCall{Kind: organizeCallMerge, Topic: en.From, Into: en.Into, Why: w, Entries: 1})
		default: // rename_topic, delete_empty, a move across topics: not in the interface
			refuse(organizeRefuseUnsupported)
			continue
		}
		taken++
	}
	var calls []organizeWeeklyCall
	for _, slug := range order {
		calls = append(calls, organizeSplitEdits(*edits[slug])...)
	}
	calls = append(calls, groups...)
	calls = append(calls, parents...)
	for i := range calls {
		if calls[i].Pending { // one batch for the user: it says what it is, whichever call opens it
			calls[i].Why = organizeWeeklyFirstW
		}
	}
	calls = append(calls, merges...)
	if len(t.Reasons) == 0 {
		t.Reasons = nil
	}
	return calls, t
}

// organizeWeeklyMaxEdits is the most edits inside a topic one call carries (the interface's own limit).
const organizeWeeklyMaxEdits = 60

// organizeSplitEdits is one topic's edits as calls of at most organizeWeeklyMaxEdits: the moves first, then the
// renames, then the folds, as the interface applies them within a call.
func organizeSplitEdits(call organizeWeeklyCall) []organizeWeeklyCall {
	type one struct {
		move   *kb.TopicMove
		rename *kb.TopicRename
		fold   *kb.TopicFold
	}
	var all []one
	for i := range call.Edits.MovePoints {
		all = append(all, one{move: &call.Edits.MovePoints[i]})
	}
	for i := range call.Edits.RenamePath {
		all = append(all, one{rename: &call.Edits.RenamePath[i]})
	}
	for i := range call.Edits.FoldPath {
		all = append(all, one{fold: &call.Edits.FoldPath[i]})
	}
	var out []organizeWeeklyCall
	for start := 0; start < len(all); start += organizeWeeklyMaxEdits {
		part := organizeWeeklyCall{Kind: call.Kind, Topic: call.Topic, Why: call.Why}
		for _, o := range all[start:min(len(all), start+organizeWeeklyMaxEdits)] {
			switch {
			case o.move != nil:
				part.Edits.MovePoints = append(part.Edits.MovePoints, *o.move)
			case o.rename != nil:
				part.Edits.RenamePath = append(part.Edits.RenamePath, *o.rename)
			default:
				part.Edits.FoldPath = append(part.Edits.FoldPath, *o.fold)
			}
			part.Entries++
		}
		out = append(out, part)
	}
	return out
}

// organizeWeeklySend makes one call of the plan through the interface, as the pipeline: a dry run with the topic's
// fingerprint, then (not dry) the call, into the round's direct batch, or its pending one, or a merge proposal of its
// own. The fingerprint is the one the inputs were made with, then each call's answer for the next on the same topic.
// ok: the call has something to do (on a dry run: would). stop: the knowledge base cannot be written; the round ends.
func (c *Component) organizeWeeklySend(e *kb.Engine, r *kbOrganizeRuns, run *organizeRound, call organizeWeeklyCall, dry bool) (ok, stop bool) {
	t := &run.Tally
	now := r.now().UTC()
	o := kb.TopicOrganize{TopicEdits: call.Edits, Why: call.Why, ExpectedFingerprint: run.Prints[call.Topic]}
	if call.Kind == organizeCallGroup {
		o.ExpectedFingerprint = "" // a group is not there yet: nothing to take a fingerprint of
	}
	send := func(o kb.TopicOrganize) (kb.TopicOrganizeResult, error) {
		if call.Kind == organizeCallMerge {
			return e.ProposeTopicMerge(call.Topic, call.Into, o, kb.PipelineWriter, now)
		}
		if r.organize != nil {
			return r.organize(e, call.Topic, o, now)
		}
		return e.OrganizeTopic(call.Topic, o, kb.PipelineWriter, true, now)
	}
	settled := func(res kb.TopicOrganizeResult, err error) bool {
		switch {
		case err == nil && !res.Stale:
			return true
		case err == nil:
			t.Stale++
		case errors.Is(err, kb.ErrReadOnly):
			stop = true
		default:
			t.Failed++
			c.host.Logf("kb: organize: a weekly call was not made: %v", err)
		}
		return false
	}
	if call.Pending { // the dry run sees what the pending batch holds already (its groups)
		o.Pending, o.Batch = true, kb.TopicBatchID(run.Pending)
	}
	o.DryRun = true
	res, err := send(o)
	if !settled(res, err) {
		return false, stop
	}
	if !organizeWeeklyWould(res) { // every edit refused: counted once, and nothing is sent
		organizeWeeklyCount(t, res)
		return false, false
	}
	if dry {
		return true, false
	}
	o.DryRun = false
	if call.Kind != organizeCallMerge && !call.Pending {
		o.Batch = kb.TopicBatchID(run.Batch)
	}
	res, err = send(o)
	if errors.Is(err, kb.ErrInvalidOrganize) && o.Batch != "" && !call.Pending { // the batch is not open any more (full): another one
		o.Batch = ""
		res, err = send(o)
	}
	if !settled(res, err) {
		return false, stop
	}
	switch {
	case res.Batch == "" || call.Kind == organizeCallMerge:
	case call.Pending:
		run.Pending = string(res.Batch)
	default:
		run.Batch = string(res.Batch)
	}
	if res.Fingerprint != "" && call.Kind != organizeCallMerge {
		run.Prints[call.Topic] = res.Fingerprint // the next call on this topic is checked against what this one left
	}
	organizeWeeklyCount(t, res)
	return true, false
}

// organizeWeeklyWould: some edit of the answer applies, waits for the user, or is proposed (on a dry run: would).
func organizeWeeklyWould(res kb.TopicOrganizeResult) bool {
	for _, op := range res.Ops {
		switch op.Outcome {
		case kb.TopicOpApplied, kb.TopicOpPending, kbwire.TopicOpProposed:
			return true
		}
	}
	return false
}

// organizeWeeklyCount counts what an answer did: one that was sent, or a dry run that refused every edit.
func organizeWeeklyCount(t *organizeWeeklyTally, res kb.TopicOrganizeResult) {
	for _, op := range res.Ops {
		switch op.Outcome {
		case kb.TopicOpApplied:
			t.Applied++
		case kb.TopicOpPending:
			t.Pending++
		case kbwire.TopicOpProposed:
			t.Proposed++
		case kb.TopicOpDropped:
			t.Dropped++
		}
	}
}
