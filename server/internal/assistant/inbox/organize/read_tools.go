package organize

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
)

func (s *Organizer) ToolList(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunList(args, func() ([]inboxreconcile.ReadItem, error) {
		cfg, err := s.host.FreshConfig(ctx)
		if err == nil {
			err = s.host.Ready(ctx)
		}
		if err != nil {
			return nil, err
		}
		return s.book.VisibleReadItems(cfg.Visibility, true), nil
	})
}

func (s *Organizer) ToolGet(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunGet(args, func(id string) (inboxreconcile.ReadItem, bool, error) {
		cfg, err := s.host.FreshConfig(ctx)
		if err == nil {
			err = s.host.Ready(ctx)
		}
		if err != nil {
			return inboxreconcile.ReadItem{}, false, err
		}
		if view, ok := s.book.ReadItemForID(id, cfg.Visibility); ok {
			return view, true, nil
		}
		stored, ok, err := s.StoredItem(ctx, id)
		if err != nil || !ok {
			return inboxreconcile.ReadItem{}, false, err
		}
		view, visible := s.book.ReadStoredItem(&stored, cfg.Visibility)
		return view, visible, nil
	})
}
