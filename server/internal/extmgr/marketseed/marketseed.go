// Package marketseed owns official marketplace startup seeding, in-place legacy spec migration, and approved pin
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

// Run performs startup migration from retired LegacySpecs, approved signing-key rotation, removal-respecting marker
// advancement, and first-time official marketplace seeding. It returns the market IDs that should be refreshed.
func Run(
	ctx context.Context,
	o extension.OfficialMarket,
	markerKey, marketsDir, pinRotatedText string,
	store Store,
	records map[string]extension.MarketRecord,
	hooks Hooks,
) ([]string, error) {
	if o.Spec == "" {
		return nil, nil
	}
	canonicalSpec, err := extension.ParseMarket(o.Spec)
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
	mark := func() error {
		if found && done.Spec == o.Spec {
			return nil
		}
		registered := done
		registered.Spec = o.Spec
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

	// 1. Migrate an existing legacy official market row in place to Official.Spec, keeping its ID, token, cache, and AddedAt.
	hasCurrentOfficial := false
	for _, rec := range records {
		if extension.IsOfficialMarket(rec.Spec) && !o.IsLegacy(rec.Spec) {
			hasCurrentOfficial = true
			break
		}
	}
	if !hasCurrentOfficial {
		ids := make([]string, 0, len(records))
		for id := range records {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			rec := records[id]
			if !o.IsLegacy(rec.Spec) {
				continue
			}
			oldSpec, oldSpecErr := extension.ParseMarket(rec.Spec)
			rec.Spec = canonicalSpec.String()
			if err := store.PutExtensionMarket(ctx, rec); err != nil {
				return nil, err
			}
			if oldSpecErr == nil && oldSpec.Kind == "git" && marketsDir != "" {
				(&extension.Market{Spec: oldSpec, Dir: marketsDir}).RemoveCheckout()
			}
			records[id] = rec
			if hooks != nil {
				hooks.RecordUpdated(rec, false)
			}
			queueRefresh(rec.ID)
			if err := mark(); err != nil {
				return nil, err
			}
			break
		}
	}

	// 2. Apply approved official signing-key rotation across all official aliases.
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

	// 3. Respect an owner's previous removal of the official market (current or legacy spec).
	if found && (done.Spec == o.Spec || o.IsLegacy(done.Spec)) {
		if done.Spec != o.Spec {
			if err := mark(); err != nil {
				return nil, err
			}
		}
		return refreshIDs, nil
	}
	for _, rec := range records {
		if extension.IsOfficialMarket(rec.Spec) {
			if err := mark(); err != nil {
				return nil, err
			}
			return refreshIDs, nil
		}
	}

	// 4. First-time seed for a fresh hub.
	rec := extension.MarketRecord{
		ID:         extension.MarketID(canonicalSpec),
		Spec:       canonicalSpec.String(),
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
