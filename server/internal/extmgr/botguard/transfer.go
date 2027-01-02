package botguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// Probe checks the program that will run, without opening a bot connection.
// Token exchange and endpoint discovery must work before either side stops.
func Probe(ctx context.Context, rt syncsucc.Runtime, reg *extension.Registry, provider, app, domain string, endpoint func(context.Context) (string, error)) (string, error) {
	hold := botport.ChannelHold(channel.Feishu, 0)
	if hold == nil || reg == nil {
		return "", capabilitywire.ErrNotOwner
	}
	id := string(hold.Tenure.Extension)
	candidate := reg.SnapshotExact(id)
	if candidate == nil || candidate.Manifest == nil || !candidate.Record.Enabled || candidate.Record.Remote != nil ||
		!slices.ContainsFunc(candidate.Manifest.Channels(), func(it channel.Item) bool { return it.ID == channel.Feishu && it.Kind == channel.KindIM }) ||
		candidate.Record.Granted.Storage == nil || !slices.Contains(candidate.Record.Granted.Storage.Records, "chat") {
		return "", errors.New("the bot needs an enabled successor with channel and chat storage access")
	}
	var cfg struct {
		App    string `json:"app_id"`
		Domain string `json:"domain"`
	}
	if err := json.Unmarshal(reg.Config(candidate), &cfg); err != nil || cfg.App != app || botcard.ResolveDomain(cfg.Domain) != botcard.ResolveDomain(domain) {
		return "", errors.New("successor app or domain differs from the paired bot")
	}
	tokens, ok := reg.LarkTokenProviderFor(provider)
	if !ok || tokens.Extension() != id {
		return "", errors.New("the selected token provider does not belong to the bot successor")
	}
	successor := syncsucc.New(rt, id, capabilitywire.ErrNotOwner)
	if _, err := successor.VerifyToken(ctx); err != nil {
		return "", err
	}
	url, err := endpoint(ctx)
	if err != nil {
		return "", fmt.Errorf("bot endpoint unavailable: %w", err)
	}
	if url == "" {
		return "", errors.New("empty bot endpoint")
	}
	return id, nil
}

type transactionStore interface {
	PutSettingsTx(context.Context, pgx.Tx, map[string]any) error
}

// Move runs inside ChangeCapabilityOwner after it has locked the generation.
// Nothing in this callback waits for either transport or makes a network call.
func Move(ctx context.Context, store any, convert botport.ConvertChat, to capabilitywire.Owner, app string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		st, ok := store.(transactionStore)
		if !ok {
			return errors.New("bot handover needs transactional settings")
		}
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plugin_channel_admissions WHERE channel_id=$1 AND state='accepted')
 OR EXISTS (SELECT 1 FROM sent_as_user WHERE connector=$2 AND let_through->>'outcome'='pending')`, channel.Feishu, cliwire.ConnectorID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return errors.New("bot has unsettled messages")
		}
		rows, err := tx.Query(ctx, `SELECT key,value FROM settings WHERE key=ANY($1) ORDER BY key FOR UPDATE`, []string{"bots.feishu", "bots.feishu.state", "channels", "channels.state"})
		if err != nil {
			return err
		}
		raw := map[string]json.RawMessage{}
		for rows.Next() {
			var key string
			var value json.RawMessage
			if err := rows.Scan(&key, &value); err != nil {
				rows.Close()
				return err
			}
			raw[key] = value
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var current struct {
			settings
			Guests []assistantwire.FeishuGuestSource `json:"guest_sources"`
		}
		if err := json.Unmarshal(raw["bots.feishu"], &current); err != nil {
			return err
		}
		if current.App != app {
			return errors.New("the bot app changed during handover")
		}
		for _, source := range GuestRecent(current.Guests, time.Now()) {
			if source.Ended == "" {
				return errors.New("a guest reply is still pending")
			}
		}
		updates, err := convert(raw, to, func() (int64, error) {
			// A migrated reply must sort before the first subsequent channel admission.
			var seq int64
			err := tx.QueryRow(ctx, "SELECT nextval(pg_get_serial_sequence('plugin_channel_admissions', 'seq'))").Scan(&seq)
			return seq, err
		})
		if err != nil {
			return err
		}
		return st.PutSettingsTx(ctx, tx, updates)
	}
}
