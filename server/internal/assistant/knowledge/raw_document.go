package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// One read per tick. Remember a denied, partial or unsupported response by
// source revision so restarts and mode changes do not keep asking for it.
func (c *Component) fillOriginalDocument(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, opt kbwire.RawSourceOptions) error {
	w, ok := c.memoryRetainer.(interface {
		MemoryDocument(context.Context, string, string) (string, error)
	})
	if !ok {
		return nil
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	key := "kb.retain.raw.pending." + string(consumer)
	var pending map[string]bool
	if _, err := st.Setting(ctx, key, &pending); err != nil {
		return err
	}
	rows, err := e.PendingDocuments(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if opt.Start != "" && !row.Seen.IsZero() && row.Seen.UTC().Format(time.DateOnly) < opt.Start {
			continue
		}
		if row.Source == "" || len(row.SensitiveCategories) > 0 || kb.DocSensitive(kb.SensitivityOfItem(row)) {
			continue
		}
		id := batchIdentity([]string{row.Source, row.ID, row.URL, row.ModifiedAt.String(), row.BodyHash, fmt.Sprint(row.Revision)})
		if pending[id] {
			continue
		}
		item, found, err := e.Store.ItemStrict(kb.KindDoc, row.ID)
		if err != nil {
			return err
		}
		if !found || item.URL != row.URL || item.Source != row.Source || !item.DocumentBodyPending() || e.ArchiveHidden(kb.KindDoc, item.ID) || len(item.SensitiveCategories) > 0 || kb.DocSensitive(kb.SensitivityOfItem(item)) || !originalProjectsAllowed(e, opt, item.Projects) {
			continue
		}
		body, err := w.MemoryDocument(ctx, item.Source, item.URL)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.rawOptions(consumer) != opt {
			return errRetainChanged
		}
		return memorypurge.CommitWork(ctx, func() error {
			if err == nil && len(body) <= kbwire.RetainContentMost && utf8.ValidString(body) && !strings.ContainsRune(body, 0) && !outboundtext.PrivacySignal(body) && !kb.PrivateProfileLine(body) {
				if err := e.Store.FillDocumentBody(item, body, time.Now()); err == nil {
					return nil
				} else if err != kb.ErrNotFound {
					return err
				}
			}
			_, err := st.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
				q := map[string]bool{}
				if len(raw) > 0 && json.Unmarshal(raw, &q) != nil {
					return nil, errRetainChanged
				}
				q[id] = true
				return json.Marshal(q)
			})
			return err
		})
	}
	return nil
}
