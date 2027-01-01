package healthtell

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// ClaimNoticeID is stable, so a notice sent again replaces the first one.
	ClaimNoticeID = "health_claim_notice"

	claimNoticeKey = "assistant.health_claim_notice"
)

// claimNoticeStore is the manager's store as the notice reads Health from it.
type claimNoticeStore interface {
	HealthAuthorityState(context.Context) (string, int64, error)
	HasLegacyHealthRecords(context.Context) (bool, error)
}

// claimMarketStore is the optional market-listing seam on the manager's store so ClaimNoticeLinkFor resolves
// the actual registered official market ID (for example, a preserved legacy ID on upgraded hubs) instead of
// always hashing Official.Spec.
type claimMarketStore interface {
	ExtensionMarkets(context.Context) ([]extension.MarketRecord, error)
}

// claimNoticeTold is the settings row that keeps the claim notice from being sent twice.
type claimNoticeTold struct {
	At time.Time `json:"at"`
}

// ClaimNoticeDue reports whether the owner has to hear that Health needs its extension: nobody has claimed Health or
// started to, the owner did not switch it off, and it was in use here, which its switch or its records show. A new
// installation has neither.
func ClaimNoticeDue(authority string, sw settings.ModuleSwitch, hasRecords bool) bool {
	return authority == healthhost.AuthorityLegacy && !slices.Contains(sw.Disabled, healthhost.ModuleID) &&
		(slices.Contains(sw.Enabled, healthhost.ModuleID) || hasRecords)
}

// ClaimNoticeLink is the extension's page in the default official market: Install while it is missing, then Open
// settings, which holds the claim. "" when the market's address cannot be read. Uses Official.SeedSpec() so it matches
// the persisted market ID seeded on both upgraded and freshly initialized hubs during rolling upgrades. Prefer
// ClaimNoticeLinkFor when a store is available so manually registered official aliases resolve to their exact ID.
func ClaimNoticeLink() string {
	spec, err := extension.ParseMarket(extension.Official.SeedSpec())
	if err != nil {
		return ""
	}
	return claimNoticeLinkForID(extension.MarketID(spec))
}

// ClaimNoticeLinkFor resolves the registered official market's ID from st when available (preserving the legacy
// official market ID on upgraded hubs), falling back to ClaimNoticeLink when no official market is registered yet
// or st does not expose ExtensionMarkets.
func ClaimNoticeLinkFor(ctx context.Context, st platform.Store) string {
	if ms, ok := st.(claimMarketStore); ok {
		if rows, err := ms.ExtensionMarkets(ctx); err == nil {
			for _, r := range rows {
				if r.ID != "" && extension.IsOfficialMarket(r.Spec) {
					return claimNoticeLinkForID(r.ID)
				}
			}
		}
	}
	return ClaimNoticeLink()
}

func claimNoticeLinkForID(marketID string) string {
	if marketID == "" {
		return ""
	}
	return "/settings/integrations/-market/" + marketID + "/" + healthhost.ProviderID
}

// TellToClaim tells the owner of an upgraded manager, once, that Health now needs its extension: the built-in module is
// gone (#42426), and until the owner installs and claims the extension its pages, entries and reminders are off. It only
// tells; it installs and claims nothing. A read or a send that fails is tried again at the next start.
func TellToClaim(ctx context.Context, st platform.Store, lang i18n.Lang, send func(ctx context.Context, title, body string) error, logf func(string, ...any)) {
	if err := tellToClaim(ctx, st, lang, send); err != nil {
		logf("health: telling the owner to claim it: %v", err)
	}
}

func tellToClaim(ctx context.Context, st platform.Store, lang i18n.Lang, send func(ctx context.Context, title, body string) error) error {
	health, ok := st.(claimNoticeStore)
	if !ok {
		return nil
	}
	var before claimNoticeTold
	if found, err := st.Setting(ctx, claimNoticeKey, &before); err != nil || found {
		return err
	}
	authority, _, err := health.HealthAuthorityState(ctx)
	if err != nil {
		return err
	}
	sw, err := settings.ReadModuleSwitch(ctx, st)
	if err != nil {
		return err
	}
	has, err := health.HasLegacyHealthRecords(ctx)
	if err != nil || !ClaimNoticeDue(authority, sw, has) {
		return err
	}
	if err := send(ctx, i18n.T(lang, "assistant-health.claim_notice_title"), i18n.T(lang, "assistant-health.claim_notice_body")); err != nil {
		return err
	}
	return st.PutSetting(ctx, claimNoticeKey, claimNoticeTold{At: time.Now().UTC()})
}
