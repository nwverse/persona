package externalsources

import (
	"context"
	"errors"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// WatchDeliveryStore is the narrow store surface needed to claim, dedupe, and roll back watch hits.
type WatchDeliveryStore interface {
	HasExternalWatchHit(context.Context, w.ExternalWatchID, string) (bool, error)
	ClaimExternalWatchHit(context.Context, w.ExternalWatchID, string, time.Time) (w.ExternalWatch, bool, error)
	ReleaseExternalWatchHit(context.Context, w.ExternalWatchID, string, time.Time) error
}

// WatchBatchClaimStore is an optional store capability for atomic multi-key batch hit claims and rollbacks.
type WatchBatchClaimStore interface {
	ClaimExternalWatchBatchHits(context.Context, w.ExternalWatchID, []string, time.Time) (w.ExternalWatch, []string, bool, error)
	ReleaseExternalWatchBatchHits(context.Context, w.ExternalWatchID, []string, time.Time) error
}

// WatchBatchHitReader is an optional store capability for checking persisted hit receipts for many keys at once.
type WatchBatchHitReader interface {
	ExistingExternalWatchHits(context.Context, w.ExternalWatchID, []string) (map[string]bool, error)
}

// WatchGateCheck evaluates any pre-delivery watch gate (such as run_if) after checking persisted hit receipts.
type WatchGateCheck func(context.Context, w.ExternalWatch, string, func(context.Context, w.ExternalWatchID, string) (bool, error)) (bool, error)

// WatchDeliverFunc dispatches a claimed watch match (notify or wake).
type WatchDeliverFunc func(context.Context, w.ExternalWatch, w.ExternalInboxWork, time.Time) error

// WatchCoalesceFunc merges a batch of matched events into one delivery payload and its deduplicated keys.
type WatchCoalesceFunc func([]w.ExternalInboxWork) (w.ExternalInboxWork, []string)

// DeliverWatches evaluates cooldown, run_if, hit claiming, acks, delivery, and rollback for one event across watches.
func (c *Component) DeliverWatches(
	ctx context.Context,
	store WatchDeliveryStore,
	now time.Time,
	work w.ExternalInboxWork,
	watches []w.ExternalWatch,
	checkGate WatchGateCheck,
	deliver WatchDeliverFunc,
) error {
	var failures []error
	for _, watch := range watches {
		if WatchInCooldown(watch, now) {
			continue
		}
		if checkGate != nil {
			if ok, err := checkGate(ctx, watch, work.Key, store.HasExternalWatchHit); err != nil || !ok {
				failures = append(failures, err)
				continue
			}
		}
		claimedWatch, claimed, err := store.ClaimExternalWatchHit(ctx, watch.ID, work.Key, now)
		if err != nil || !claimed {
			failures = append(failures, err)
			continue
		}
		c.host.WatchesChanged(ctx)
		c.AcknowledgeWatchMatch(ctx, claimedWatch, work, now)
		if deliverErr := deliver(ctx, claimedWatch, work, now); deliverErr != nil {
			failures = append(failures, deliverErr)
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			releaseErr := store.ReleaseExternalWatchHit(releaseCtx, claimedWatch.ID, work.Key, now)
			if releaseErr == nil {
				c.host.WatchesChanged(releaseCtx)
			}
			cancel()
			if releaseErr != nil {
				failures = append(failures, releaseErr)
			}
		}
	}
	return errors.Join(failures...)
}

// DeliverWatchBatch delivers one coalesced trailing-debounce batch for watch while preserving all safety
// gates: cooldown, run_if, atomic multi-key dedupe/rollback, partial-claim filtering, ack rate limits, and freshness.
func (c *Component) DeliverWatchBatch(
	ctx context.Context,
	store WatchDeliveryStore,
	now time.Time,
	watch w.ExternalWatch,
	batch []w.ExternalInboxWork,
	coalesce WatchCoalesceFunc,
	checkGate WatchGateCheck,
	deliver WatchDeliverFunc,
) error {
	if len(batch) == 0 {
		return nil
	}
	if WatchInCooldown(watch, now) {
		return nil
	}
	batchKeys := make([]string, 0, len(batch))
	for _, item := range batch {
		batchKeys = append(batchKeys, item.Key)
	}
	hitMap := map[string]bool{}
	if reader, ok := store.(WatchBatchHitReader); ok {
		var err error
		hitMap, err = reader.ExistingExternalWatchHits(ctx, watch.ID, batchKeys)
		if err != nil {
			return err
		}
	} else {
		for _, key := range batchKeys {
			hit, err := store.HasExternalWatchHit(ctx, watch.ID, key)
			if err != nil {
				return err
			}
			hitMap[key] = hit
		}
	}
	unclaimed := make([]w.ExternalInboxWork, 0, len(batch))
	for _, item := range batch {
		if !hitMap[item.Key] {
			unclaimed = append(unclaimed, item)
		}
	}
	if len(unclaimed) == 0 {
		return nil
	}
	coalesced, keys := coalesce(unclaimed)
	if len(keys) == 0 {
		return nil
	}
	if checkGate != nil {
		if ok, err := checkGate(ctx, watch, keys[0], store.HasExternalWatchHit); err != nil || !ok {
			return err
		}
	}
	var claimedWatch w.ExternalWatch
	var claimedKeys []string
	var claimed bool
	var err error
	batchStore, hasBatchStore := store.(WatchBatchClaimStore)
	if hasBatchStore {
		claimedWatch, claimedKeys, claimed, err = batchStore.ClaimExternalWatchBatchHits(ctx, watch.ID, keys, now)
	} else {
		claimedWatch, claimed, err = store.ClaimExternalWatchHit(ctx, watch.ID, coalesced.Key, now)
		if claimed {
			claimedKeys = []string{coalesced.Key}
		}
	}
	if err != nil || !claimed {
		return err
	}
	c.host.WatchesChanged(ctx)

	ackItems := unclaimed
	if hasBatchStore && len(claimedKeys) < len(keys) {
		claimedSet := make(map[string]bool, len(claimedKeys))
		for _, k := range claimedKeys {
			claimedSet[k] = true
		}
		filtered := make([]w.ExternalInboxWork, 0, len(claimedKeys))
		for _, item := range unclaimed {
			if claimedSet[item.Key] {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) > 0 {
			coalesced, _ = coalesce(filtered)
			ackItems = filtered
		}
	}

	// Iterate newest-first per Ref so long bursts use the freshest arrival time for ack freshness checks.
	ackedRefs := map[w.ExternalRef]bool{}
	for i := len(ackItems) - 1; i >= 0; i-- {
		item := ackItems[i]
		if !ackedRefs[item.Ref] {
			ackedRefs[item.Ref] = true
			c.AcknowledgeWatchMatch(ctx, claimedWatch, item, now)
		}
	}

	if deliverErr := deliver(ctx, claimedWatch, coalesced, now); deliverErr != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		var releaseErr error
		if hasBatchStore {
			releaseErr = batchStore.ReleaseExternalWatchBatchHits(releaseCtx, claimedWatch.ID, claimedKeys, now)
		} else {
			releaseErr = store.ReleaseExternalWatchHit(releaseCtx, claimedWatch.ID, coalesced.Key, now)
		}
		if releaseErr == nil {
			c.host.WatchesChanged(releaseCtx)
		}
		cancel()
		return errors.Join(deliverErr, releaseErr)
	}
	return nil
}
