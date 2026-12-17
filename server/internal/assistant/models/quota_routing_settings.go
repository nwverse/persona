package models

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The assistant.quota_routing setting (docs/assistant/model-profiles.md "Quota routing"): the mode quota routing runs
// in and the scorer's numbers. It is read at each dispatch, so a change applies to the next one with no restart.

// quotaRoutingConfigTTL is how long a read of the setting is reused. A change made through this component clears the
// copy at once; the term only bounds how late a change written elsewhere is seen.
const quotaRoutingConfigTTL = 15 * time.Second

// quotaRoutingState is what the component keeps for quota routing: the last read of its setting and the quality
// holds in force.
type quotaRoutingState struct {
	mu      sync.Mutex
	at      time.Time
	cfg     quotaroute.Config
	quality quotaroute.QualityBook
}

// quotaRoutingConfig is the setting resolved over its defaults. Without a store, or with a stored document that no
// longer reads, it is the default: shadow mode, in which the earlier chooser decides.
func (c *Component) quotaRoutingConfig(ctx context.Context) quotaroute.Config {
	st := &c.quotaRouting
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.at.IsZero() && time.Since(st.at) < quotaRoutingConfigTTL {
		return st.cfg
	}
	st.at = time.Now()
	cfg, err := c.storedQuotaRouting(ctx)
	if err != nil {
		c.host.Logf("quota routing setting: %v", err)
	}
	st.cfg = cfg
	return st.cfg
}

// storedQuotaRouting is the stored setting laid over the defaults: the defaults alone when nothing is stored, and
// also, next to the error, when what is stored does not read.
func (c *Component) storedQuotaRouting(ctx context.Context) (quotaroute.Config, error) {
	cfg := quotaroute.DefaultConfig()
	store := c.host.Store()
	if store == nil {
		return cfg, nil
	}
	var raw json.RawMessage
	found, err := store.Setting(ctx, quotaroute.SettingKey, &raw)
	if err != nil || !found {
		return cfg, err
	}
	return cfg.Edit(raw)
}

// QuotaRoutingDocument returns the resolved quota routing setting as JSON for the persona_settings get action: every
// field with its effective value.
func (c *Component) QuotaRoutingDocument(ctx context.Context) (string, error) {
	cfg, err := c.storedQuotaRouting(ctx)
	if err != nil {
		return "", err
	}
	return string(cfg.Document()), nil
}

// QuotaRoutingChange is a validated settings-tool edit of assistant.quota_routing, shaped like TerminalCooldownChange:
// the root package adapts it into its own change type, and validation and persistence stay here.
type QuotaRoutingChange struct {
	before    string
	after     string
	unchanged bool
	cardText  func(l i18n.Lang) string
	apply     func(ctx context.Context) (string, error)
}

func (c *QuotaRoutingChange) Before() string              { return c.before }
func (c *QuotaRoutingChange) After() string               { return c.after }
func (c *QuotaRoutingChange) Unchanged() bool             { return c.unchanged }
func (c *QuotaRoutingChange) CardText(l i18n.Lang) string { return c.cardText(l) }
func (c *QuotaRoutingChange) Apply(ctx context.Context) (string, error) {
	return c.apply(ctx)
}

// PrepareQuotaRouting validates a sparse settings document, lays it over the stored one and prepares the write. The
// fields a document leaves out keep their stored value; an edit that changes nothing is reported unchanged, so it
// raises no approval card.
func (c *Component) PrepareQuotaRouting(ctx context.Context, raw json.RawMessage) (*QuotaRoutingChange, error) {
	store := c.host.Store()
	if store == nil {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	saved, _ := c.storedQuotaRouting(ctx) // a stored document that no longer reads is replaced: the defaults stand in
	merged, err := saved.Edit(raw)
	if err != nil {
		return nil, err
	}
	summary := saved.Changes(merged)
	change := &QuotaRoutingChange{before: string(saved.Document()), after: string(merged.Document()), unchanged: summary == ""}
	if change.unchanged {
		return change, nil
	}
	change.cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_quota_routing", i18n.Args{"changes": i18n.Verbatim(summary)})
	}
	change.apply = func(ctx context.Context) (string, error) {
		if err := store.PutSetting(ctx, quotaroute.SettingKey, merged.Document()); err != nil {
			return "", err
		}
		c.quotaRouting.mu.Lock()
		c.quotaRouting.at = time.Time{}
		c.quotaRouting.mu.Unlock()
		return quotaroute.SettingKey + " saved; it applies to the next dispatch", nil
	}
	return change, nil
}
