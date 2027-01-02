package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProbedAgent accepts a completed launcher probe or reports why starting
// the conversation would have failed before delivery.
func ProbedAgent(launcher string, d proto.LauncherDetail, err error) (string, error) {
	if err != nil { // the caller's or the probe's: one that ran out of time sent nothing, a coded, retryable refusal
		return "", nodekit.PreparationFailed(fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %w", launcher, err))
	}
	if d.Error != "" {
		return "", fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %s", launcher, d.Error)
	}
	switch d.Agent {
	case "claude":
		return "claude", nil
	case "codex", string(proto.DriverFamilyTraex):
		return d.Agent, nil
	}
	return "", fmt.Errorf("启动器 %s 跑的是 %s，Persona 助手只能用启动 Claude Code、Codex、TRAE CLI 或能当助手的 runtime 的启动器（比如 DSH 插件的）：在 设置 › 助手 换一个", launcher, d.Agent)
}

// ResumeLauncher keeps the protocol of an existing conversation even when
// the configured default has switched to another kind of agent. Ask for the
// stored launcher's kind only if the requested launcher cannot resume it.
func ResumeLauncher(ctx context.Context, kind, launcher, stored string, resolve func(context.Context, string) (string, error)) (string, bool, error) {
	if kind == "" {
		return launcher, false, nil
	}
	askedKind, err := resolve(ctx, launcher)
	if err != nil {
		return "", false, err
	}
	if askedKind == kind {
		return launcher, false, nil
	}
	if stored != "" {
		storedKind, err := resolve(ctx, stored)
		if err != nil {
			return "", false, err
		}
		if storedKind == kind {
			return stored, true, nil
		}
	}
	return kind, true, nil
}
