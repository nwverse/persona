package source

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SettleConnector files the connector's open items its rules now leave out (made under older rules, a muted
// source…) as done, with why; nothing is deleted. The hub asks the connector (inbox.settle).
func (d *Desk) SettleConnector(ctx context.Context, id string) []ledger.Ref {
	threads := d.OpenThreads(id)
	if len(threads) == 0 {
		return nil
	}
	var res struct {
		Over map[string]string `json:"over"`
	}
	if err := d.host.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxSettle,
		map[string]any{"source": id, "threads": threads}, &res); err != nil {
		d.host.Logf("inbox: %s: settle: %v", id, err)
		return nil
	}
	if len(res.Over) == 0 {
		return nil
	}
	return d.Over(id, res.Over, time.Now())
}
