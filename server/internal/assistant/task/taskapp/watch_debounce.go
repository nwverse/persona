package taskapp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	// debounceScopePageSize bounds each keyset-paginated read of one debounce scope.
	debounceScopePageSize = 256
	// debounceScopeMaxPages caps single-scope traversal (256*32 = 8192 pending rows in one chat)
	// to prevent unbounded memory growth; exceeding the cap fails safe without firing early.
	debounceScopeMaxPages = 32
)

var errDebounceScopeIncomplete = errors.New("debounce scope exceeded bounded page scan")

// ExternalScopedPendingInboxStore reads incomplete durable outbox events strictly for one
// (provider, channel, container) scope in keyset-paginated chronological slices.
type ExternalScopedPendingInboxStore interface {
	PendingExternalInboxEventsForScope(context.Context, w.ExternalDebounceScope, time.Time, string, int) ([]w.ExternalInboxWork, bool, error)
}

// ExternalWatchBatchHitReader checks persisted hit receipts for a slice of event keys in one query.
type ExternalWatchBatchHitReader interface {
	ExistingExternalWatchHits(context.Context, w.ExternalWatchID, []string) (map[string]bool, error)
}

// ExternalWatchHitReader is an optional store capability for checking whether (watch_id, event_key)
// already has a persisted hit receipt before including an event in a debounced batch.
type ExternalWatchHitReader interface {
	HasExternalWatchHit(context.Context, w.ExternalWatchID, string) (bool, error)
}

// ExternalBatchWatchHost is an optional host capability for delivering a coalesced trailing-debounce
// batch of matched events for one watch rule.
type ExternalBatchWatchHost interface {
	WatchesBatch(context.Context, time.Time, w.ExternalWatch, []w.ExternalInboxWork) error
}

// WatchBypassesDebounce reports whether ev is a direct message or owner @mention.
// Direct messages and @mentions never wait behind trailing group debounce.
func WatchBypassesDebounce(ev w.ExternalInboxEvent) bool {
	kind := strings.TrimSpace(string(ev.Kind))
	if strings.EqualFold(kind, string(w.InboxItemKindDM)) || strings.EqualFold(kind, string(w.InboxItemKindMention)) {
		return true
	}
	return slices.Contains(ev.Mentions, w.ExternalMentionMe) || slices.Contains(ev.Mentions, w.ExternalMentionDirect)
}

func externalWatchEligible(cand w.ExternalInboxWork, tier string) bool {
	if tier == tierNoise {
		return false
	}
	if cand.WatchOnly || tier == TerminalWatchOnly {
		return true
	}
	return tier == tierAction || tier == ImmediateAction || cand.EntityState.IsTerminal() || hasPendingWatches(cand.Plan, tier)
}

// WatchDebounceScope extracts the effective durable query scope for ev, matching WatchDebounceScopeKey
// even when ev.Ref.Container is cleared (for example message-ID mail events).
func WatchDebounceScope(ev w.ExternalInboxEvent) w.ExternalDebounceScope {
	scope := w.ExternalDebounceScope{
		Provider:      ev.Ref.Provider,
		Channel:       ev.Ref.Channel,
		ContainerKind: ev.Ref.Container.Kind,
		ContainerID:   ev.Ref.Container.ID,
	}
	if scope.ContainerID == "" {
		if chats := ev.Tags["chat"]; len(chats) > 0 && strings.TrimSpace(chats[0]) != "" {
			scope.ChatTag = strings.TrimSpace(chats[0])
		} else if ev.InboxID != "" {
			scope.InboxID = ev.InboxID
		} else {
			scope.EventKey = ev.Key
		}
	}
	return scope
}

// WatchDebounceScopeKey isolates trailing debounce by (watch, provider/channel, effective container/chat/inbox).
func WatchDebounceScopeKey(watchID w.ExternalWatchID, ev w.ExternalInboxEvent) string {
	scope := WatchDebounceScope(ev)
	containerKind := string(scope.ContainerKind)
	containerID := string(scope.ContainerID)
	if containerID == "" {
		switch {
		case scope.ChatTag != "":
			containerKind = "chat"
			containerID = scope.ChatTag
		case scope.InboxID != "":
			containerKind = "inbox"
			containerID = string(scope.InboxID)
		default:
			containerKind = "event"
			containerID = scope.EventKey
		}
	}
	return strings.Join([]string{
		string(watchID),
		string(scope.Provider),
		string(scope.Channel),
		containerKind,
		containerID,
	}, "\x00")
}

// CoalesceExternalWatchBatch merges matched events from one (watch, scope) trailing-debounce window
// into a single delivery payload while preserving all event keys (for atomic dedupe), senders,
// prior links, and clear topic boundaries when a group has multiple active topics.
func CoalesceExternalWatchBatch(batch []w.ExternalInboxWork) (w.ExternalInboxWork, []string) {
	if len(batch) == 0 {
		return w.ExternalInboxWork{}, nil
	}
	ordered := make([]w.ExternalInboxWork, 0, len(batch))
	seenKey := make(map[string]bool, len(batch))
	for _, item := range batch {
		if item.Key != "" && seenKey[item.Key] {
			continue
		}
		if item.Key != "" {
			seenKey[item.Key] = true
		}
		ordered = append(ordered, item)
	}
	slices.SortFunc(ordered, func(a, b w.ExternalInboxWork) int {
		if d := a.ReceivedAt.Compare(b.ReceivedAt); d != 0 {
			return d
		}
		return cmp.Compare(a.Key, b.Key)
	})
	if len(ordered) == 1 {
		return ordered[0], []string{ordered[0].Key}
	}

	keys := make([]string, 0, len(ordered))
	var senders []string
	seenSender := map[string]bool{}
	var firstURL string
	baseRef := ordered[0].Ref
	sameItem := true

	type topicGroup struct {
		item  w.ExternalRefNode
		items []w.ExternalInboxWork
	}
	var topics []topicGroup
	topicIdx := map[w.ExternalRefNode]int{}

	for _, item := range ordered {
		keys = append(keys, item.Key)
		if item.Ref.Item != baseRef.Item {
			sameItem = false
		}
		for _, s := range item.Senders {
			s = strings.TrimSpace(s)
			if s != "" && !seenSender[s] {
				seenSender[s] = true
				senders = append(senders, s)
			}
		}
		if firstURL == "" && strings.TrimSpace(item.URL) != "" {
			firstURL = strings.TrimSpace(item.URL)
		}
		if idx, ok := topicIdx[item.Ref.Item]; ok {
			topics[idx].items = append(topics[idx].items, item)
		} else {
			topicIdx[item.Ref.Item] = len(topics)
			topics = append(topics, topicGroup{item: item.Ref.Item, items: []w.ExternalInboxWork{item}})
		}
	}

	merged := ordered[len(ordered)-1]
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	merged.Key = "batch:" + hex.EncodeToString(sum[:16])
	merged.Senders = senders
	merged.URL = firstURL
	if !sameItem {
		// Preserve container scope without falsely attributing multi-topic messages to one topic.
		merged.Ref.Item = w.ExternalRefNode{}
	}

	var lines []string
	if len(topics) > 1 {
		lines = append(lines, fmt.Sprintf("[Coalesced %d messages across %d topics in this chat]", len(ordered), len(topics)))
		for _, tg := range topics {
			if tg.item == (w.ExternalRefNode{}) {
				lines = append(lines, "[Main chat]")
			} else {
				lines = append(lines, fmt.Sprintf("[Topic %s:%s]", tg.item.Kind, tg.item.ID))
			}
			for _, item := range tg.items {
				lines = append(lines, "- "+formatCoalescedEventLine(item))
			}
		}
	} else {
		lines = append(lines, fmt.Sprintf("[Coalesced %d messages in this chat]", len(ordered)))
		for i, item := range ordered {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, formatCoalescedEventLine(item)))
		}
	}
	combined := strings.Join(lines, "\n")
	merged.Summary = combined
	merged.Body = combined
	merged.Payload = combined
	return merged, keys
}

func formatCoalescedEventLine(item w.ExternalInboxWork) string {
	sender := ""
	for _, s := range item.Senders {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			sender = trimmed
			break
		}
	}
	text := strings.TrimSpace(item.Body)
	if text == "" {
		text = strings.TrimSpace(item.Summary)
	}
	if text == "" {
		text = strings.TrimSpace(item.Title)
	}
	var b strings.Builder
	if sender != "" {
		b.WriteString(sender)
		b.WriteString(": ")
	}
	b.WriteString(text)
	if u := strings.TrimSpace(item.URL); u != "" {
		b.WriteString(" (")
		b.WriteString(u)
		b.WriteString(")")
	}
	return b.String()
}

type scopedPendingCache struct {
	rows     []w.ExternalInboxWork
	complete bool
}

type debouncedScopeDecision struct {
	deferredUntil time.Time
	deferredKeys  map[string]bool
	flushedKeys   map[string]bool
	settledOrHit  map[string]bool
}

type debounceSweepState struct {
	scopeRows      map[w.ExternalDebounceScope]scopedPendingCache
	gateCache      map[string]string
	selectCache    map[string]ExternalSelection
	hitCache       map[w.ExternalWatchID]map[string]bool
	watchScopeEval map[string]*debouncedScopeDecision
}

func newDebounceSweepState() *debounceSweepState {
	return &debounceSweepState{
		scopeRows:      map[w.ExternalDebounceScope]scopedPendingCache{},
		gateCache:      map[string]string{},
		selectCache:    map[string]ExternalSelection{},
		hitCache:       map[w.ExternalWatchID]map[string]bool{},
		watchScopeEval: map[string]*debouncedScopeDecision{},
	}
}

func (d *debounceSweepState) noteGate(key, tier string) {
	if d != nil && key != "" {
		d.gateCache[key] = tier
	}
}

func (d *debounceSweepState) noteSelection(key string, sel ExternalSelection) {
	if d != nil && key != "" {
		d.selectCache[key] = sel
	}
}

func (s *externalDispatcher) loadPendingForScope(
	ctx context.Context,
	store ExternalDispatchStore,
	state *debounceSweepState,
	scope w.ExternalDebounceScope,
	fallback []w.ExternalInboxWork,
	forceReload bool,
) (scopedPendingCache, error) {
	if !forceReload {
		if cached, ok := state.scopeRows[scope]; ok {
			return cached, nil
		}
	}
	pageSize := debounceScopePageSize
	if pageSize <= 0 {
		pageSize = 256
	}
	maxPages := debounceScopeMaxPages
	if maxPages <= 0 {
		maxPages = 32
	}
	if scopedStore, ok := store.(ExternalScopedPendingInboxStore); ok {
		var all []w.ExternalInboxWork
		seen := map[string]bool{}
		var afterAt time.Time
		var afterID string
		complete := false
		for range maxPages {
			page, hasMore, err := scopedStore.PendingExternalInboxEventsForScope(ctx, scope, afterAt, afterID, pageSize)
			if err != nil {
				return scopedPendingCache{}, err
			}
			for _, row := range page {
				if row.Key != "" && seen[row.Key] {
					continue
				}
				if row.Key != "" {
					seen[row.Key] = true
				}
				all = append(all, row)
			}
			if !hasMore {
				complete = true
				break
			}
			if len(page) == 0 {
				break
			}
			last := page[len(page)-1]
			if last.Key == afterID && last.ReceivedAt.Equal(afterAt) {
				break
			}
			afterAt = last.ReceivedAt
			afterID = last.Key
		}
		res := scopedPendingCache{rows: all, complete: complete}
		state.scopeRows[scope] = res
		return res, nil
	}
	var filtered []w.ExternalInboxWork
	for _, row := range fallback {
		if WatchDebounceScope(row.ExternalInboxEvent) == scope {
			filtered = append(filtered, row)
		}
	}
	res := scopedPendingCache{rows: filtered, complete: true}
	state.scopeRows[scope] = res
	return res, nil
}

func (s *externalDispatcher) lookupWatchHitsBatch(
	ctx context.Context,
	store ExternalDispatchStore,
	state *debounceSweepState,
	watchID w.ExternalWatchID,
	keys []string,
) (map[string]bool, error) {
	cached := state.hitCache[watchID]
	if cached == nil {
		cached = map[string]bool{}
		state.hitCache[watchID] = cached
	}
	var missing []string
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, known := cached[k]; !known {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return cached, nil
	}
	if batchReader, ok := store.(ExternalWatchBatchHitReader); ok {
		found, err := batchReader.ExistingExternalWatchHits(ctx, watchID, missing)
		if err != nil {
			return nil, err
		}
		for _, k := range missing {
			cached[k] = found[k]
		}
		return cached, nil
	}
	if singleReader, ok := store.(ExternalWatchHitReader); ok {
		for _, k := range missing {
			hit, err := singleReader.HasExternalWatchHit(ctx, watchID, k)
			if err != nil {
				return nil, err
			}
			cached[k] = hit
		}
		return cached, nil
	}
	for _, k := range missing {
		cached[k] = false
	}
	return cached, nil
}

func (s *externalDispatcher) runEventWatches(
	ctx context.Context,
	store ExternalDispatchStore,
	cfg *w.InboxVisibilityConfig,
	state *debounceSweepState,
	readyBatch []w.ExternalInboxWork,
	now time.Time,
	ev w.ExternalInboxWork,
	watches []w.ExternalWatch,
	stage string,
) (nextDue time.Time, retryAt time.Time, err error) {
	var standard []w.ExternalWatch
	var debounced []w.ExternalWatch
	for _, watch := range watches {
		if watch.DebounceSeconds > 0 && !WatchBypassesDebounce(ev.ExternalInboxEvent) {
			debounced = append(debounced, watch)
		} else {
			standard = append(standard, watch)
		}
	}
	if len(standard) > 0 {
		readyWatches, delayDue := splitWatchesByDelay(now, ev.ReceivedAt, standard)
		if len(readyWatches) > 0 {
			if retry, werr := s.pace.Route(ev.Key, stage, s.Watches(ctx, now, ev, readyWatches), now); werr != nil {
				return time.Time{}, retry, werr
			}
		}
		nextDue = earliestTime(nextDue, delayDue)
	}
	if len(debounced) == 0 {
		return nextDue, time.Time{}, nil
	}
	scope := WatchDebounceScope(ev.ExternalInboxEvent)
	batchHost, hasBatchHost := s.ExternalDispatchHost.(ExternalBatchWatchHost)

	for _, watch := range debounced {
		scopeKey := WatchDebounceScopeKey(watch.ID, ev.ExternalInboxEvent)
		forceReload := false
		if prev, ok := state.watchScopeEval[scopeKey]; ok {
			switch {
			case prev.flushedKeys[ev.Key]:
				// Only skip events that were actually included in the delivered batch.
				continue
			case prev.settledOrHit[ev.Key]:
				continue
			case prev.deferredKeys[ev.Key] && !prev.deferredUntil.IsZero():
				nextDue = earliestTime(nextDue, prev.deferredUntil)
				continue
			default:
				// ev was not present in the earlier scope snapshot (e.g., arrived concurrently
				// after an earlier flush/scan): reload scope freshly so ev is never dropped.
				forceReload = true
				delete(state.watchScopeEval, scopeKey)
			}
		}
		scoped, loadErr := s.loadPendingForScope(ctx, store, state, scope, readyBatch, forceReload)
		if loadErr != nil {
			retry, werr := s.pace.Route(ev.Key, stage, loadErr, now)
			return time.Time{}, retry, werr
		}
		if !scoped.complete {
			// Fail safe: never compute trailing quietness from a truncated scope.
			retry, werr := s.pace.Route(ev.Key, stage, errDebounceScopeIncomplete, now)
			return time.Time{}, retry, werr
		}
		candidates := make([]w.ExternalInboxWork, 0, len(scoped.rows)+1)
		candidates = append(candidates, scoped.rows...)
		candidates = append(candidates, ev)
		var matchedCands []w.ExternalInboxWork
		var matchedKeys []string
		seenCand := map[string]bool{}
		settledOrHit := map[string]bool{}
		for _, cand := range candidates {
			if seenCand[cand.Key] {
				continue
			}
			seenCand[cand.Key] = true
			if WatchBypassesDebounce(cand.ExternalInboxEvent) {
				continue
			}
			if WatchDebounceScopeKey(watch.ID, cand.ExternalInboxEvent) != scopeKey {
				continue
			}
			// Check settled/excluded/muted state via Gate.
			candTier, cachedGate := state.gateCache[cand.Key]
			if !cachedGate {
				var gerr error
				candTier, gerr = s.Gate(ctx, cand, cfg)
				if gerr != nil {
					retry, werr := s.pace.Route(ev.Key, stage, gerr, now)
					return time.Time{}, retry, werr
				}
				state.noteGate(cand.Key, candTier)
			}
			if candTier == tierNoise {
				settledOrHit[cand.Key] = true
				continue
			}
			if cand.Key != ev.Key && !externalWatchEligible(cand, candTier) {
				continue
			}
			// Only events that actually match this watch participate in its debounce window.
			candSel, cachedSel := state.selectCache[cand.Key]
			if !cachedSel {
				var serr error
				selCand := cand
				if cand.WatchOnly || candTier == TerminalWatchOnly {
					selCand.WatchOnly = true
				}
				candSel, serr = s.Select(ctx, selCand)
				if serr != nil {
					retry, werr := s.pace.Route(ev.Key, stage, serr, now)
					return time.Time{}, retry, werr
				}
				state.noteSelection(cand.Key, candSel)
			}
			matchedWatch := slices.ContainsFunc(candSel.Watches(), func(wRule w.ExternalWatch) bool {
				return wRule.ID == watch.ID
			})
			if !matchedWatch {
				continue
			}
			matchedCands = append(matchedCands, cand)
			matchedKeys = append(matchedKeys, cand.Key)
		}
		hitMap, herr := s.lookupWatchHitsBatch(ctx, store, state, watch.ID, matchedKeys)
		if herr != nil {
			retry, werr := s.pace.Route(ev.Key, stage, herr, now)
			return time.Time{}, retry, werr
		}
		var bucket []w.ExternalInboxWork
		for _, cand := range matchedCands {
			if hitMap[cand.Key] {
				settledOrHit[cand.Key] = true
				continue
			}
			bucket = append(bucket, cand)
		}
		if len(bucket) == 0 {
			state.watchScopeEval[scopeKey] = &debouncedScopeDecision{settledOrHit: settledOrHit}
			continue
		}
		var latestAt time.Time
		deferredKeys := make(map[string]bool, len(bucket))
		for _, item := range bucket {
			deferredKeys[item.Key] = true
			at := item.ReceivedAt
			if at.IsZero() {
				at = now
			}
			if latestAt.IsZero() || at.After(latestAt) {
				latestAt = at
			}
		}
		quietDue := latestAt.Add(time.Duration(watch.DebounceSeconds) * time.Second)
		if quietDue.After(now) {
			state.watchScopeEval[scopeKey] = &debouncedScopeDecision{
				deferredUntil: quietDue,
				deferredKeys:  deferredKeys,
				settledOrHit:  settledOrHit,
			}
			nextDue = earliestTime(nextDue, quietDue)
			continue
		}
		var deliverErr error
		if hasBatchHost {
			deliverErr = batchHost.WatchesBatch(ctx, now, watch, bucket)
		} else {
			coalesced, _ := CoalesceExternalWatchBatch(bucket)
			deliverErr = s.Watches(ctx, now, coalesced, []w.ExternalWatch{watch})
		}
		if retry, werr := s.pace.Route(ev.Key, stage, deliverErr, now); werr != nil {
			return time.Time{}, retry, werr
		}
		flushedKeys := make(map[string]bool, len(bucket))
		for _, item := range bucket {
			flushedKeys[item.Key] = true
			state.hitCache[watch.ID][item.Key] = true
		}
		state.watchScopeEval[scopeKey] = &debouncedScopeDecision{
			flushedKeys:  flushedKeys,
			settledOrHit: settledOrHit,
		}
	}
	return nextDue, time.Time{}, nil
}
