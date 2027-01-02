package organize

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Folders (docs/assistant/inbox.md "Folders", #2463): each item can be filed under a "/"-separated path
// ("work/alerts/engine"), every segment a folder level, so the inbox can be browsed as a tree. A step of the triage
// pass (assist.FileFolders) asks the small-task model, in batches, where the items without a folder go: it sees the folders
// in use (to reuse them, so the tree stays stable), the user's folder rules and the moves the user made by hand. An
// item the model filed keeps its folder when new messages come in; one the user filed (FolderBy "user", even into no
// folder) is never touched again. Off until the user turns it on (setting inbox_folders): it spends model calls.

// folder is one folder in use: items filed exactly there (Count) and how many of them are open.
type folder struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
	Open  int    `json:"open"`
}

var errBadFolder = i18n.ErrEnglish("inbox-errors.bad_folder")

// setFolderConfig changes what is given (nil: as it is), keeping it before memory changes; turning folders on starts
// a pass.
func (s *Organizer) setFolderConfig(ctx context.Context, enabled *bool, rules *string) error {
	_, turnedOn, err := s.book.SetPathConfig(ctx, enabled, rules)
	if err != nil {
		return err
	}
	if turnedOn {
		s.FileFoldersSoon(ctx)
	}
	return nil
}

// FileFoldersSoon starts a folder pass in the background when folders are on and one is not running already.
func (s *Organizer) FileFoldersSoon(ctx context.Context) {
	b := s.book
	on := b.PathConfigSnapshot().Enabled()
	if !on || !s.foldering.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.host.Launch(func() {
		defer s.foldering.Unlock()
		assist.FileFolders(ctx, s.book, s.host)
	})
}

// setInboxFolder is the user's move: folder files the item there ("" in no folder), nil hands it back to the model.
// A failed write puts the item back as it was.
func (s *Organizer) setInboxFolder(ctx context.Context, id string, folder *string) (record.InboxItem, int, error) {
	it, err := s.book.MovePath(ctx, id, folder)
	if err != nil {
		switch {
		case errors.Is(err, ledger.ErrBadPath):
			return record.InboxItem{}, http.StatusBadRequest, errBadFolder
		case errors.Is(err, ledger.ErrNoItem):
			return record.InboxItem{}, http.StatusNotFound, err
		case errors.Is(err, ledger.ErrNotPersisted):
			return record.InboxItem{}, http.StatusInternalServerError, ledger.ErrNotPersisted
		default:
			return record.InboxItem{}, http.StatusInternalServerError, err
		}
	}
	if folder == nil {
		s.FileFoldersSoon(ctx)
	}
	return it, http.StatusOK, nil
}

// ---- the assistant's tools: inbox_folders, inbox_move (prompts/mcp/inbox, #3099) ----

// folderToolItems is how many items inbox_folders lists at most.
const folderToolItems = 50

// ToolFolders lists the folders in use (every source's) and, given a folder (that folder and below) or unfiled
// (items in no folder), the items there, open first and then newest first, with the ids inbox_move takes.
func (s *Organizer) ToolFolders(ctx context.Context, args json.RawMessage) (string, error) {
	req, err := inboxreconcile.ParseFoldersRequest(args)
	if err != nil {
		return "", err
	}
	cfg, err := s.host.FreshConfig(ctx)
	if err == nil {
		err = s.host.Ready(ctx)
	}
	if err != nil {
		return "", err
	}
	data := s.book.PathTool(cfg.Visibility, req.WantsItems())
	folders := make([]inboxreconcile.FolderStat, len(data.Paths()))
	for i, x := range data.Paths() {
		folders[i] = inboxreconcile.NewFolderStat(x.Path(), x.Count(), x.Open())
	}
	return inboxreconcile.FormatFolders(data.Enabled(), folders, data.Items(), req, folderToolItems), nil
}

func (s *Organizer) ToolMove(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunMove(args, func() error { return s.host.Ready(ctx) }, s.book.ExistingIDs, func(id string, f *string) error { _, _, err := s.setInboxFolder(ctx, id, f); return err })
}

func (s *Organizer) registerFolders(handle func(string, http.HandlerFunc)) {
	state := func(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) map[string]any {
		cfg, rows := s.book.PathState(all, visCfg, allowed, ext)
		folders := make([]folder, len(rows))
		for i, x := range rows {
			folders[i] = folder{Path: x.Path(), Count: x.Count(), Open: x.Open()}
		}
		return map[string]any{"enabled": cfg.Enabled(), "rules": cfg.Rules(), "folders": folders}
	}
	handle("GET /api/v1/inbox/folders", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxFolders(s.gate, w, r, state)
	})
	// {"enabled"?, "rules"?}: what is given changes.
	handle("PUT /api/v1/inbox/folders", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxFoldersPut(s.gate, w, r, func(ctx context.Context, enabled *bool, rules *string) error {
			return s.setFolderConfig(ctx, enabled, rules)
		}, state)
	})
	// {"folder": "a/b"} files the item there by hand, {"folder": ""} in no folder (the model leaves it alone too),
	// {"folder": null} hands it back to the model.
	handle("PUT /api/v1/inbox/{id}/folder", func(w http.ResponseWriter, r *http.Request) {
		if !s.gate.ItemUp(w, r) {
			return
		}
		var in struct {
			Folder *string `json:"folder"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		it, code, err := s.setInboxFolder(r.Context(), r.PathValue("id"), in.Folder)
		if err != nil {
			apierr.Write(w, code, err)
			return
		}
		apierr.WriteJSON(w, it)
	})
}
