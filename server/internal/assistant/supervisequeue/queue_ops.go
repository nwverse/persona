package supervisequeue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// MoveToFront shifts element i of q to index 0, keeping the relative order of earlier elements.
func MoveToFront[M any](q []M, i int) {
	if i <= 0 || i >= len(q) {
		return
	}
	msg := q[i]
	copy(q[1:i+1], q[:i])
	q[0] = msg
}

// CountWaitingRelays counts non-withdrawn queued messages (expanding supervision digests by signal count and other
// entries by 1+coalesced) plus kept later messages.
func CountWaitingRelays[M any](queue []M, laterCount int, itemWeight func(M) int) int {
	count := laterCount
	for _, m := range queue {
		count += itemWeight(m)
	}
	return count
}

// DemoteQueuedToLater moves eligible sibling entries behind queue[0] into later[id], rolling back cleanly if persist
// fails. appendLater persists one sibling when using a dedicated later store; saveRelay commits the updated queue.
func DemoteQueuedToLater[M any](
	queues map[string][]M,
	laters map[string][]M,
	id string,
	laterMax int,
	headMatches func(M) bool,
	eligible func(M) bool,
	prepare func(*M),
	appendLater func(*M) (int64, error),
	rollbackLater func([]int64),
	saveRelay func() error,
) map[string][]M {
	q := queues[id]
	if len(q) <= 1 || !headMatches(q[0]) {
		return laters
	}
	siblings, drop := CollectSafetyCarry(q, len(laters[id]), laterMax, eligible)
	if len(drop) == 0 {
		return laters
	}
	if laters == nil {
		laters = map[string][]M{}
	}
	prevLater, prevQueue := slices.Clone(laters[id]), slices.Clone(q)
	var addedIDs []int64
	for i := range siblings {
		prepare(&siblings[i])
		if appendLater != nil {
			lid, err := appendLater(&siblings[i])
			if err != nil {
				if rollbackLater != nil {
					rollbackLater(addedIDs)
				}
				laters[id] = prevLater
				return laters
			}
			addedIDs = append(addedIDs, lid)
		}
		laters[id] = append(laters[id], siblings[i])
	}
	queues[id] = DropIndices(q, drop)
	if err := saveRelay(); err != nil {
		queues[id] = prevQueue
		laters[id] = prevLater
		if rollbackLater != nil {
			rollbackLater(addedIDs)
		}
	}
	return laters
}

// PruneHeldQueues prunes stale standalone permission wakes, migrates live wakes to their current rung, deletes expired
// spoke stamps for empty queues, and returns due conversation IDs plus whether queues changed.
func PruneHeldQueues[M any](
	queues map[string][]M,
	spoke map[string]time.Time,
	now time.Time,
	presentWindow time.Duration,
	skipConv func(id string) bool,
	standalone func(M) bool,
	pendingPerm func(id string, m M) bool,
	liveRung func(M) (string, bool),
	msgID func(to string, m M) string,
	isDue func(id string) bool,
) (due []string, pruned bool) {
	type wakeMove struct {
		to  string
		msg M
	}
	var moves []wakeMove
	for id, q := range queues {
		if skipConv(id) {
			continue
		}
		kept := make([]M, 0, len(q))
		for _, m := range q {
			if !standalone(m) || pendingPerm(id, m) {
				kept = append(kept, m)
				continue
			}
			if cur, live := liveRung(m); live && cur != "" && cur != id {
				moves = append(moves, wakeMove{to: cur, msg: m})
			}
			pruned = true
		}
		if len(kept) != len(q) {
			if len(kept) == 0 {
				delete(queues, id)
				continue
			}
			queues[id] = kept
		}
		if skipConv(id) {
			continue
		}
		if isDue(id) {
			due = append(due, id)
		}
	}
	for _, wm := range moves {
		wid := msgID(wm.to, wm.msg)
		if !slices.ContainsFunc(queues[wm.to], func(m M) bool { return msgID(wm.to, m) == wid }) {
			queues[wm.to] = append(queues[wm.to], wm.msg)
		}
	}
	for id, at := range spoke {
		if len(queues[id]) == 0 && now.Sub(at) >= presentWindow {
			delete(spoke, id)
		}
	}
	return due, pruned
}

// CollectHandoverMarks gathers answered timestamps on asker's queue and in-doubt handover tokens on replier's queue.
func CollectHandoverMarks[M any](
	askerQueue, replierQueue []M,
	answerOf func(M) (string, time.Time),
	inDoubtHandover func(M) (string, bool),
) (answered map[string][]time.Time, inDoubt map[string]bool) {
	answered, inDoubt = map[string][]time.Time{}, map[string]bool{}
	for _, m := range askerQueue {
		if ans, at := answerOf(m); ans != "" {
			answered[ans] = append(answered[ans], at)
		}
	}
	for _, m := range replierQueue {
		if ho, ok := inDoubtHandover(m); ok && ho != "" {
			inDoubt[ho] = true
		}
	}
	return answered, inDoubt
}

// ObserveOwnerTurns updates active owner-turn entries against a node's session list, returning which IDs expired or
// finished.
func ObserveOwnerTurns(
	list []proto.Session,
	now time.Time,
	startWait, maxTurn time.Duration,
	activeIDs func() []string,
	get func(id string) (at time.Time, working, workingSinceInput, agyUnknown, ok bool),
	set func(id string, working, workingSinceInput, agyUnknown bool),
	drop func(id string),
) {
	for _, id := range activeIDs() {
		if at, _, _, _, ok := get(id); ok && now.Sub(at) > maxTurn {
			drop(id)
		}
	}
	for i := range list {
		c := &list[i]
		id, status := c.SessionID, c.Status
		at, working, workingSinceInput, _, ok := get(id)
		if !ok {
			continue
		}
		switch {
		case status == proto.StatusWorking:
			working, workingSinceInput = true, true
		case status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusInterrupted || status == proto.StatusOffline:
			if working || now.Sub(at) > startWait || IdleParkedRuntimeQueue(*c) {
				drop(id)
				continue
			}
		}
		agyUnknown := workingSinceInput && status == proto.StatusUnknown && !c.Starting && c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.HostAgy && c.Agent == "agy"
		set(id, working, workingSinceInput, agyUnknown)
	}
}

// CollectDueQueueAlerts marks and collects overdue queued relays across queues, rolling back the alerted flag if save
// fails.
func CollectDueQueueAlerts[M, A any](
	queues map[string][]M,
	draining map[string]bool,
	collect func(to string, q []M, idx int, m *M) (A, bool),
	rollback func(to string, q []M, a A),
	save func() error,
) []A {
	var alerts []A
	for to, q := range queues {
		for j := range q {
			if j == 0 && draining[to] {
				continue
			}
			if a, ok := collect(to, q, j, &q[j]); ok {
				alerts = append(alerts, a)
			}
		}
	}
	if len(alerts) == 0 {
		return nil
	}
	if err := save(); err != nil {
		for _, a := range alerts {
			for to, q := range queues {
				rollback(to, q, a)
			}
		}
		return nil
	}
	return alerts
}

// RelayHeadCovered reports whether a delivered supervision head covers all remaining signals of a withdrawn queue head.
func RelayHeadCovered[S any](sentSupervision, sentWithdrawn, curWithdrawn, sameID bool, remaining, delivered []S, sameSignal func(a, b S) bool) bool {
	if !sentSupervision || sentWithdrawn || !curWithdrawn || !sameID {
		return false
	}
	for _, g := range remaining {
		if !slices.ContainsFunc(delivered, func(old S) bool { return sameSignal(old, g) }) {
			return false
		}
	}
	return true
}

// PopQueueHead removes index 0 from queues[id] (deleting the map entry when empty).
func PopQueueHead[M any](queues map[string][]M, id string) {
	q := queues[id]
	if len(q) <= 1 {
		delete(queues, id)
		return
	}
	queues[id] = slices.Clone(q[1:])
}

// OwnersPresent builds the active owner-presence map from spoke timestamps and active owner turns.
func OwnersPresent(spoke map[string]time.Time, turns map[string]time.Time, now time.Time, presentWindow, maxTurn time.Duration) map[string]time.Time {
	present := map[string]time.Time{}
	for id, at := range spoke {
		if now.Sub(at) < presentWindow {
			present[id] = at
		}
	}
	for id, at := range turns {
		if now.Sub(at) < maxTurn && at.After(present[id]) {
			present[id] = at
		}
	}
	return present
}

// ClearMatchingSetupNotices removes all setup notice records matching match from notified.
func ClearMatchingSetupNotices(notified map[string][]string, match func(conv, machine string) bool) (map[string][]string, bool) {
	if len(notified) == 0 {
		return notified, false
	}
	cur, changed := notified, false
	for _, conv := range slices.Collect(maps.Keys(notified)) {
		if match(conv, "") {
			var c bool
			cur, c = ClearSetupNotice(cur, conv)
			changed = changed || c
		}
	}
	return cur, changed
}

// RelayDrainRetryWait returns the next drain timer wait after a drain attempt finishes, or (0, false) when no timer
// should be armed (including safety-refusal holds, which never start a timed retry).
func RelayDrainRetryWait(retry, retryGap time.Duration, err error, keep, leaves, refused bool, failure int) (time.Duration, bool) {
	if errors.Is(err, ErrSafetyRefusalHeld) {
		return 0, false
	}
	if retry > 0 {
		return retry, true
	}
	if err != nil && !keep && !leaves && !refused && failure != FailureInDoubt && retryGap > 0 {
		return retryGap, true
	}
	return 0, false
}

// RunSafetyHoldObserve updates tracker from list and invokes the lifecycle callbacks for recovery, escalation,
// notifications, and publication.
func RunSafetyHoldObserve(
	tracker *SafetyHoldTracker,
	list []proto.Session,
	mainID, bgID string,
	waitingCount func(string) int,
	clearNotices func([]string),
	onLeave func(),
	onEnter func(),
	notify func(string),
	escalate func(string),
	publish func(),
) {
	enteredAny, leftAny, recoveredIDs, notifyIDs, escalateIDs := ObserveSafetyHoldRows(tracker, list, mainID, bgID, waitingCount)
	if len(recoveredIDs) > 0 && clearNotices != nil {
		clearNotices(recoveredIDs)
	}
	if leftAny && onLeave != nil {
		onLeave()
	}
	if enteredAny && onEnter != nil {
		onEnter()
	}
	for _, id := range notifyIDs {
		if notify != nil {
			notify(id)
		}
	}
	for _, id := range escalateIDs {
		if escalate != nil {
			escalate(id)
		}
	}
	if (enteredAny || leftAny) && publish != nil {
		publish()
	}
}

// CheckSafetyGate evaluates the single automatic-wake safety-refusal gate for a node send into session id.
func CheckSafetyGate(
	ctx context.Context,
	tracker *SafetyHoldTracker,
	params map[string]any,
	lookup func() (proto.Session, bool),
	onBlocked func(),
) (blocked, claimed bool) {
	if HasOwnerSafetyBypass(ctx) {
		return false, false
	}
	if src, _ := params["message_source"].(*proto.MessageSource); src != nil && src.OwnerQuoted {
		return false, false
	}
	c, ok := lookup()
	if !ok {
		return false, false
	}
	blocked, claimed = tracker.ClaimRelease(c)
	if blocked && onBlocked != nil {
		onBlocked()
	}
	return blocked, claimed
}

// NormalizeRelayTimes normalizes timestamp fields in-place to UTC without monotonic readings for value equality.
func NormalizeRelayTimes(ts ...*time.Time) {
	for _, t := range ts {
		*t = t.Round(0).UTC()
	}
}

// TakeRelayHeadWithReplay removes queues[id][0] when it matches msg or is covered by it, acknowledging covered signals
// and collecting withdrawn signals to replay into pending.
func TakeRelayHeadWithReplay[M, S any](
	queues map[string][]M,
	pending *map[string]S,
	id string,
	msg M,
	replayOK, withdrawn bool,
	sameHead func(cur, sent M) bool,
	covered func(cur, sent M) bool,
	decode func(M) ([]S, bool),
	ackPending func(map[string]S, []S),
	signalID func(S) string,
) (replay []S, taken bool) {
	q := queues[id]
	if len(q) == 0 {
		return nil, false
	}
	cov := covered(q[0], msg)
	if !sameHead(q[0], msg) && !cov {
		return nil, false
	}
	if cov {
		if signals, ok := decode(msg); ok {
			ackPending(*pending, signals)
			if len(*pending) == 0 {
				*pending = nil
			}
		}
	}
	if replayOK && withdrawn {
		if signals, ok := decode(msg); ok {
			if *pending == nil {
				*pending = map[string]S{}
			}
			for _, g := range signals {
				sid := signalID(g)
				if cur, exists := (*pending)[sid]; exists {
					replay = append(replay, cur)
				} else {
					(*pending)[sid] = g
					replay = append(replay, g)
				}
			}
		}
	}
	PopQueueHead(queues, id)
	return replay, true
}

// GroupAndDrainByMachine groups conversation IDs by their machine, drains each machine, and clears expired spoke times
// for drained conversations without an active owner turn.
func GroupAndDrainByMachine(
	ids []string,
	machineOf func(id string) string,
	drain func(machine string, convs []string) bool,
	clearDrainedSpoke func(drained []string),
) {
	if len(ids) == 0 {
		return
	}
	byMachine := map[string][]string{}
	for _, id := range ids {
		if m := machineOf(id); m != "" {
			byMachine[m] = append(byMachine[m], id)
		}
	}
	var drained []string
	for machine, batch := range byMachine {
		if drain(machine, batch) {
			drained = append(drained, batch...)
		}
	}
	if len(drained) > 0 && clearDrainedSpoke != nil {
		clearDrainedSpoke(drained)
	}
}

// MoveRelayIntoQueue inserts msg into queues[to] once (deduped by msgID) using InsertQueued and rolls back on save
// failure.
func MoveRelayIntoQueue[M any](
	queues map[string][]M,
	to string,
	msg M,
	draining, headPinned bool,
	msgID func(to string, m M) string,
	tierOf func(M) int,
	save func() error,
) (inserted, ok bool) {
	id := msgID(to, msg)
	q := queues[to]
	if slices.ContainsFunc(q, func(m M) bool { return msgID(to, m) == id }) {
		return false, true
	}
	queues[to] = InsertQueued(q, msg, draining || headPinned, tierOf)
	if save() != nil {
		if len(q) == 0 {
			delete(queues, to)
		} else {
			queues[to] = q
		}
		return false, false
	}
	return true, true
}

// RecordDrainFailure applies post-send failure backoff, setup backoff, offline backoff, origin-recheck marking,
// placeholder wait, and role-change tracking under the caller's relay lock. Safety-refusal holds return immediately
// without recording failure backoff or timers.
func RecordDrainFailure(
	id, shortID, msgID, machineOfflineCode string,
	err error,
	failure int,
	backoff, retry, retryGap time.Duration,
	now time.Time,
	placeholder, deferGone, background, roleChange bool,
	failedAt *map[string]time.Time,
	msgFailedAt *map[string]map[string]time.Time,
	msgBackoff *map[string]map[string]time.Duration,
	originChecked *map[string]map[string]bool,
	placeholderWait *map[string]bool,
	roleChangeMap *map[string]bool,
	offline *OfflineTracker,
	recordSetup func() (time.Duration, func(context.Context)),
	then func(context.Context),
) (nextRetry time.Duration, nextThen func(context.Context), recheckOrigin, offlineHandled bool, offlineLog string) {
	if errors.Is(err, ErrSafetyRefusalHeld) {
		return retry, then, false, false, ""
	}
	if *failedAt == nil {
		*failedAt = map[string]time.Time{}
	}
	(*failedAt)[id] = now
	SetNested(msgFailedAt, id, msgID, now)
	if UsesSetupBackoff(failure, err) {
		setupWait, notify := recordSetup()
		retry = max(retry, setupWait)
		then = ChainCtxFunc(then, notify)
	} else if failure == FailureNotNow {
		code, _ := ErrorCode(err)
		if d, line, ok := offline.RecordIfOffline(shortID, id, err, code, machineOfflineCode, retryGap, now); ok {
			retry, offlineLog, offlineHandled = max(retry, d), line, true
		}
	}
	recheckOrigin = failure == FailureOriginUnavailable && !(*originChecked)[id][msgID]
	if recheckOrigin {
		SetNested(originChecked, id, msgID, true)
	}
	if backoff > 0 {
		SetNested(msgBackoff, id, msgID, backoff)
	} else {
		DeleteNested(*msgBackoff, id, msgID)
	}
	if placeholder {
		if *placeholderWait == nil {
			*placeholderWait = map[string]bool{}
		}
		(*placeholderWait)[id] = true
		if deferGone && retry == 0 {
			retry = retryGap
		}
	}
	if roleChange {
		if *roleChangeMap == nil {
			*roleChangeMap = map[string]bool{}
		}
		(*roleChangeMap)[id] = background
	}
	return retry, then, recheckOrigin, offlineHandled, offlineLog
}

// ResumeSetupTargets clears matching setup holds and optional setup notices, clears retry state for each cleared
// conversation, and invokes wake(id, machine) for each non-draining conversation that still has queued relays.
func ResumeSetupTargets(
	setup *SetupTracker,
	notified *map[string][]string,
	machine, sid string,
	clearNotice, loaded bool,
	sameMachine func(a, b string) bool,
	saveNotified func(),
	clearRetry func(id string),
	hasQueuedAndIdle func(id string) bool,
) (ids, machines []string) {
	match := func(conv, recordedMachine string) bool {
		if sid != "" {
			return conv == sid
		}
		return machine == "" || recordedMachine == "" || sameMachine(recordedMachine, machine)
	}
	convs, convMachines := setup.ClearMatching(sid, match)
	if clearNotice && loaded {
		if next, changed := ClearMatchingSetupNotices(*notified, match); changed {
			*notified = next
			saveNotified()
		}
	}
	for i, id := range convs {
		clearRetry(id)
		if loaded && hasQueuedAndIdle(id) {
			ids = append(ids, id)
			machines = append(machines, convMachines[i])
		}
	}
	return ids, machines
}



