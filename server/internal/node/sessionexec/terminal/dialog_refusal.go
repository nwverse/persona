package terminal

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n Input) namedSendRefusal(ctx context.Context, id string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.DialogOpen {
		return err
	}
	if sessionexec.DeliveredOf(re) != sessionexec.DeliveredNone {
		return err
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	var head, picker string
	_ = json.Unmarshal(data["dialog"], &head)
	_ = json.Unmarshal(data["picker"], &picker)
	if head == "" {
		head = n.dialogs.DialogHeadline(ctx, id)
	}
	if head == "" {
		return err
	}
	head = ClipDialog(head, 120)
	data["session_id"], _ = json.Marshal(id)
	data["dialog"], _ = json.Marshal(head)
	key := "rpc-errors.dialog_open_agent"
	if picker == "effort" { // Claude Code's /effort picker: Esc closes it, and dismiss_notice may (#34199)
		key = "rpc-errors.dialog_open_agent_effort_picker"
	}
	message := i18n.T(i18n.From(ctx), key, i18n.Args{"agent": id, "dialog": head})
	return sessionexec.Refusal(re.Code, message, data)
}
