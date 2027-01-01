package codexdaemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
)

// DesktopModes is session.modes for a chat of the Codex App: its model and effort. Permission modes remain the
// App's to change.
func (n *Registry) DesktopModes(ctx context.Context, id string, src Source, model, mode, effort string) error {
	if mode != "" {
		return fmt.Errorf("Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改")
	}
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if _, _, err := n.Owner(id); err == nil {
		return codexdesktop.Refusal("codex_read_only", "这个会话没有终端或启动器控制能力，请在原 app-server 中操作")
	} else if !errors.Is(err, ErrNoOwner) {
		return codexdesktop.Refusal("codex_read_only", err.Error())
	}
	return n.app.Change(ctx, id, src.Desktop(), model, effort, n.state)
}
