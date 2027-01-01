// Package marketseed owns official marketplace startup seeding, legacy-official compatibility, and approved pin
// rotation policy for extmgr. It runs on caller-provided callbacks so the root package stays within its size budget.
//
//persona:layer library
package marketseed

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store is the narrow persistence seam seed needs (setting marker + market rows).
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
	PutExtensionMarket(ctx context.Context, rec extension.MarketRecord) error
}

// Hooks receives in-memory state updates after each persisted record mutation.
type Hooks interface {
	RecordUpdated(rec extension.MarketRecord, clearIndex bool)
	RecordInserted(rec extension.MarketRecord)
}

// Run performs startup official marketplace seeding and approved signing-key rotation while preserving bidirectional
// rolling-upgrade (N-1 rollback) compatibility:
//
//   - Existing hubs that already have a legacy official market row (Official.LegacySpecs, e.g.
//     github:nwverse/persona-extensions) keep their persisted MarketRecord.ID and MarketRecord.Spec unchanged in
//     Postgres so an N-1 binary rolled back against the same database still recognizes the official market, keeps its
//     compiled-in pin and official provenance, and never seeds a duplicate row. At runtime, extension.Market.FetchSigned
//     routes legacy official rows to Official.Spec (github:nwverse/persona@catalog) first with fallback to the stored
//     legacy spec, and marketseed queues a background refresh on startup.
//   - Owners who previously removed the legacy official market keep it removed (marker is left untouched if already
//     matching Official.Spec or a LegacySpec, avoiding any one-way marker rewrite that would confuse a rolled-back N-1
//     binary into re-seeding the removed market).
//   - Fresh hubs seed Official.SeedSpec() (during the N-1 transition window, the downgrade-compatible persisted spec
//     github:nwverse/persona-extensions) with the compiled-in signing key, so rolling back even a brand-new hub to an
//     N-1 binary preserves official market recognition, compiled-in pin, provenance, and removal marker without seeding
//     a duplicate. At runtime, Market.fetchRaw still reads Official.Spec (github:nwverse/persona@catalog) first.
func Run(
	ctx context.Context,
	o extension.OfficialMarket,
	markerKey, _ string,
	pinRotatedText string,
	store Store,
	records map[string]extension.MarketRecord,
	hooks Hooks,
) ([]string, error) {
	if o.Spec == "" {
		return nil, nil
	}
	if _, err := extension.ParseMarket(o.Spec); err != nil {
		return nil, err
	}
	seedSpec, err := extension.ParseMarket(o.SeedSpec())
	if err != nil {
		return nil, err
	}
	var done struct {
		Spec string `json:"spec"`
	}
	found, err := store.Setting(ctx, markerKey, &done)
	if err != nil {
		return nil, err
	}
	// Preserve a recognized official marker (current or legacy), and write SeedSpec() on first seed so an N-1 rollback
	// recognizes the marker and never re-seeds a duplicate or a removed official marketplace.
	mark := func() error {
		if found && (done.Spec == o.Spec || o.IsLegacy(done.Spec)) {
			return nil
		}
		registered := done
		registered.Spec = seedSpec.String()
		if err := store.PutSetting(ctx, markerKey, registered); err != nil {
			return err
		}
		done, found = registered, true
		return nil
	}
	var refreshIDs []string
	queueRefresh := func(id string) {
		if id != "" && !slices.Contains(refreshIDs, id) {
			refreshIDs = append(refreshIDs, id)
		}
	}

	// 1. Apply approved official signing-key rotation across all official aliases (current and legacy).
	rotated := false
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		rec := records[id]
		if !extension.IsOfficialMarket(rec.Spec) || rec.SigningKey == "" || rec.SigningKey == o.SigningKey ||
			!slices.Contains(o.PreviousSigningKeys, rec.SigningKey) {
			continue
		}
		key, err := extension.ParseSigningKey(o.SigningKey)
		if err != nil {
			return nil, err
		}
		if err := mark(); err != nil {
			return nil, err
		}
		rec.SigningKey = o.SigningKey
		rec.Signature = extension.MarketSignature{State: extension.SigKeyChanged, KeyID: extension.KeyID(key)}
		rec.Error = pinRotatedText
		if err := store.PutExtensionMarket(ctx, rec); err != nil {
			return nil, err
		}
		records[id] = rec
		if hooks != nil {
			hooks.RecordUpdated(rec, true)
		}
		queueRefresh(rec.ID)
		rotated = true
	}
	if rotated {
		return refreshIDs, nil
	}

	// 2. If any official market row already exists (current or legacy), keep it without rewriting its persisted spec
	// so N-1 rollback remains lossless; queue a refresh for legacy rows so they pick up Official.Spec immediately.
	hasOfficial := false
	for _, id := range ids {
		rec := records[id]
		if extension.IsOfficialMarket(rec.Spec) {
			hasOfficial = true
			if o.IsLegacy(rec.Spec) {
				queueRefresh(rec.ID)
			}
		}
	}
	if hasOfficial {
		if err := mark(); err != nil {
			return nil, err
		}
		return refreshIDs, nil
	}

	// 3. Respect an owner's previous removal of the official market (whether recorded under Official.Spec or LegacySpecs).
	if found && (done.Spec == o.Spec || o.IsLegacy(done.Spec)) {
		return refreshIDs, nil
	}

	// 4. First-time seed for a fresh hub (persisting SeedSpec() for N-1 rollback safety; runtime fetch still hits Official.Spec first).
	rec := extension.MarketRecord{
		ID:         extension.MarketID(seedSpec),
		Spec:       seedSpec.String(),
		SigningKey: o.SigningKey,
		AddedAt:    time.Now(),
		Warnings:   []string{},
		Signature:  extension.MarketSignature{State: extension.SigInvalid},
		Error:      i18n.T(i18n.Default, "extension-market_security.cache"),
	}
	if err := store.PutExtensionMarket(ctx, rec); err != nil {
		return nil, err
	}
	records[rec.ID] = rec
	if hooks != nil {
		hooks.RecordInserted(rec)
	}
	if err := mark(); err != nil {
		return nil, err
	}
	queueRefresh(rec.ID)
	return refreshIDs, nil
}
