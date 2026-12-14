package views

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h pagesHook) PageOperation(ctx context.Context, lang i18n.Lang, ui string, in wire.UIRequest, device, key, digest string, expected *int64) (json.RawMessage, error) {
	service := h.svc()
	if service == nil {
		return nil, pagesRefusal(http.StatusServiceUnavailable, "unavailable", "unavailable")
	}
	return service.PageOperation(ctx, lang, ui, in, device, key, digest, expected)
}

func (c *Component) PageOperation(ctx context.Context, lang i18n.Lang, ui string, in wire.UIRequest, device, key, digest string, expected *int64) (json.RawMessage, error) {
	reader, ok := c.host.Store().(db.OperationReader)
	if !ok || !c.PagesManager() {
		return nil, pagesRefusal(http.StatusServiceUnavailable, "unavailable", "unavailable")
	}
	action, _ := splitPageAction(in.Action)
	state := readPageState(in.State)
	kind := "page_action"
	switch action {
	case "persona.receipt":
		kind = ""
	case "persona.pin", "persona.unpin", "persona.rename", "persona.remove", "persona.restore", "persona.delete":
		kind = "page"
	default:
		if action == "" || ownAction(action) {
			return nil, pagesRefusal(http.StatusBadRequest, "bad_request", "bad_action")
		}
	}
	if state.Form == "history" || state.Form == "version" || ui != PagesIndex && !PageIDPattern.MatchString(ui) {
		return nil, pagesRefusal(http.StatusBadRequest, "bad_request", "bad_action")
	}
	payload := []any{ui, in.Action, in.Values, state.P, state.V}
	op, err := db.NewOperation(cmp.Or(c.host.AssistantID(), assistantwire.AssistantID), kind, key, digest, expected, payload)
	if err != nil {
		return nil, &extmgr.PagesError{Status: http.StatusBadRequest, Code: "bad_request", Err: err}
	}
	if err := reader.ReadOperation(ctx, op); err != nil {
		return nil, operationError(err)
	}
	if op.Receipt() != nil {
		return op.Receipt(), nil
	}
	if kind == "" {
		return nil, pagesRefusal(http.StatusNotFound, "not_found", "not_found")
	}
	_, err = c.pageUI(ctx, lang, ui, in, device, op)
	if err != nil && !errors.Is(err, db.ErrOperationReplay) {
		return nil, operationError(err)
	}
	if op.Receipt() == nil {
		return nil, pagesRefusal(http.StatusBadRequest, "bad_request", "bad_action")
	}
	return op.Receipt(), nil
}

func operationError(err error) error {
	switch {
	case errors.Is(err, db.ErrPayloadMismatch):
		return &extmgr.PagesError{Status: http.StatusConflict, Code: "payload_mismatch", Err: err}
	case errors.Is(err, db.ErrVersionConflict):
		return &extmgr.PagesError{Status: http.StatusConflict, Code: "version_conflict", Err: err}
	}
	return err
}
