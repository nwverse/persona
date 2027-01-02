package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Agent start speed is a one-start choice, never a launcher default or a resume
// setting. Validation and coded refusals live here so every start path agrees.
func speedRefusal(code, reason string) error {
	return sessionexec.Refusal(code, reason, map[string]any{"reason": reason})
}

func checkSpeed(speed, resume string) error {
	if !proto.ValidSpeed(speed) {
		return speedRefusal("agent_speed_invalid", fmt.Sprintf("Agent speed %q is not standard, fast or ultrafast; choose one of those or leave speed out", speed))
	}
	if proto.FasterSpeed(speed) && resume != "" {
		return speedRefusal("agent_speed_start_only", fmt.Sprintf("Speed %q applies only to a new Agent start, not a resume; leave speed out to use the launcher's own setting", speed))
	}
	return nil
}

func unsupportedSpeed(launcher, speed string) error {
	return speedRefusal("agent_speed_unsupported", fmt.Sprintf("Launcher %q cannot apply speed %q to a new Agent start; leave speed out or choose standard", launcher, speed))
}

// prepareSessionStartSpeed rejects requests that would otherwise reach a
// desktop app, external runtime, or built-in runtime dispatch path (such as
// cursor-acp) before those paths can probe availability or start anything.
func (n *Node) prepareSessionStartSpeed(ctx context.Context, speed, launcher, agentType, host, resume string) (string, error) {
	speed = strings.TrimSpace(speed)
	if err := checkSpeed(speed, resume); err != nil {
		return "", err
	}
	if !proto.FasterSpeed(speed) {
		return speed, nil
	}
	if !n.terminalSpeedSupported(startflow.WithHost(ctx, host), launcher) {
		return "", unsupportedSpeed(launcher, speed)
	}
	if runtimeextras.WorkAgentKind(launcher, n.startAgentType(launcher, agentType)) == "cursor" && !proto.SpeedSupported("cursor", speed) {
		return "", unsupportedSpeed(launcher, speed)
	}
	return speed, nil
}

func (n *Node) terminalSpeedSupported(ctx context.Context, launcher string) bool {
	if proto.IsExternalLauncher(launcher) || desktopLauncher(launcher) || codexAppLauncher(launcher) {
		return false
	}
	if runtime := runtimeowner.IsEngine(n.StartKind(ctx)); runtime {
		return false
	}
	h, _ := n.startRuntimeIn(ctx, launcher)
	return h == nil
}

func (n *Node) checkStartServiceTier(ctx context.Context, tier, speed, launcher, agentType, resume string) error {
	if tier == "" {
		return nil
	}
	if speed != "" || (tier != "priority" && tier != "ultrafast") {
		return speedRefusal("agent_speed_invalid", i18n.T(i18n.From(ctx), "rpc-errors.agent_speed_tier_value"))
	}
	if resume != "" {
		return speedRefusal("agent_speed_start_only", i18n.T(i18n.From(ctx), "rpc-errors.agent_speed_tier_new"))
	}
	if !n.terminalSpeedSupported(ctx, launcher) || runtimeextras.WorkAgentKind(launcher, n.startAgentType(launcher, agentType)) == "cursor" {
		return unsupportedSpeed(launcher, tier)
	}
	return nil
}

// applyStartSpeed resolves the actual terminal dispatch, which can differ from
// a declared agent type when the launcher is Codex.
func applySpeed(m *modelswitch.Execution, launcher, agent string, codex bool) error {
	speed := m.Speed
	if !proto.FasterSpeed(speed) {
		m.Speed = ""
		return nil
	}
	if codex && agent != "traex" {
		agent = "codex"
	} else if agent == "codex" {
		// A name alone does not prove that this is the terminal Codex path.
		return unsupportedSpeed(launcher, speed)
	}
	if !proto.SpeedSupported(agent, speed) {
		return unsupportedSpeed(launcher, speed)
	}
	if agent == "codex" {
		m.ServiceTier = proto.CodexServiceTier(speed)
	} else {
		m.FastMode = true
	}
	return nil
}

// Why a start's goal cannot be had: refused before anything starts, in the words the node's other start refusals use
// (agentexec/claude/ultracode), which the caller may put on the task.
const (
	goalNotClaude  = "只有新起的 Claude Code 或 Codex Agent 才能设开始时目标"
	goalResumed    = "恢复的会话不设开始时目标（会覆盖它原来的目标）"
	goalTooLong    = "目标太长，没有设 /goal"
	goalNoPrompt   = "开始时目标要跟在第一条消息后面设，这次启动没有第一条消息"
	goalScreenless = "这个会话所在的终端不能读屏或按键，没法设 /goal"
)

// checkStartGoal refuses, before anything starts, a start whose goal (cleaned) cannot be had: kind is the agent the
// start runs ("claude", or what the launcher, a runtime or an app makes it), resume the session it resumes, prompt
// the first message the goal is set after, hostKind the host the start runs in (its own, else the default).
func checkGoal(hosts *host.Registry, goal, kind, hostKind, resume, prompt string) error {
	switch {
	case goal == "":
		return nil
	case strings.TrimSpace(prompt) == "":
		return sessionexec.Refusal(proto.CodeStartGoalUnsupported, goalNoPrompt, nil)
	case utf8.RuneCountInString(goal) > proto.StartGoalMax:
		return sessionexec.Refusal(proto.CodeStartGoalUnsupported, goalTooLong, nil)
	case resume != "":
		return sessionexec.Refusal(proto.CodeStartGoalUnsupported, goalResumed, nil)
	case kind != "claude" && kind != "codex": // Codex's goal: codex_start_goal.go
		return sessionexec.Refusal(proto.CodeStartGoalUnsupported, goalNotClaude, nil)
	}
	if h := hosts.Get(hostKind); h != nil && !termflow.DrivesScreen(h) { // botmux may hand /goal over as a plain message
		return sessionexec.Refusal(proto.CodeStartGoalUnsupported, goalScreenless, nil)
	}
	return nil
}

// desktopLauncher: name is the desktop app's launcher, not a login shell's of that name. The classification core
// lives in the desktop package; the node supplies its live shell-launcher set.
func desktopLauncher(name string) bool {
	return desktop.IsLauncher(name, runtimeowner.ShellLauncherNames())
}

// codexAppLauncher: name is the Codex App's launcher, not a login shell's of that name.
func codexAppLauncher(name string) bool {
	return name == codexdesktop.Launcher && !runtimeowner.ShellLauncherNames()[name]
}

// CheckCodexStartSpeed verifies the selected model's own catalog. Codex accepts
// an unadvertised tier without complaining, so argv alone is not validation.
func (n *Node) checkCodexStartSpeed(ctx context.Context, launcher, model, tier string) error {
	catalog, err := n.launcherModels(ctx, launcher, "codex", false)
	selected := model
	if selected == "" {
		selected = (switchSessions{n}).LauncherModel(launcher)
	}
	if err == nil && codexmodels.AdvertisesTier(catalog, selected, tier) {
		return nil
	}
	name := selected
	if name == "" {
		name = "the launcher's default model"
	}
	return speedRefusal("agent_speed_model", fmt.Sprintf("Codex model %q does not advertise service tier %q; choose an advertised speed or standard", name, tier))
}

func ompStartModelHost(kind string) bool {
	return kind == proto.EngineHerdr || kind == proto.EngineOrca
}

// Both the model picker and the start verify that this launcher runs omp and forwards the requested model.
func (n *Node) checkOmpStartModel(ctx context.Context, launcher, model string) error {
	if launcher != "omp" || !ompStartModelHost(n.StartKind(ctx)) {
		return ompOptionsRefusal(ctx)
	}
	if _, managed := n.managed.Launcher(launcher); managed || n.runtimeOfIn(ctx, launcher) != nil {
		return ompOptionsRefusal(ctx)
	}
	agent, err := n.launcherModelCheck(ctx, launcher, model)
	if err == nil && agent != "omp" {
		return ompOptionsRefusal(ctx)
	}
	return err
}

// CheckStart validates a start's arguments and returns the directory (~ expanded, home when empty) and launcher.
// agentType is the agent the start dispatches (start's kind: an explicit agent_type wins); empty: the launcher's own.
func (n *Node) checkStart(cwd, launcher, resume, mode, effort, agentType string) (string, string, error) {
	if proto.IsExternalLauncher(launcher) {
		return "", "", nodeassistant.ExternalRefusal(context.Background(), "adapter_purpose_unsupported")
	}
	if launcher == "" {
		launcher = "claude"
	}
	if !launchers.ValidName(launcher) && n.runtimeOf(launcher) == nil {
		return "", "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if resume != "" && !nodeclient.ValidSessionID(resume) {
		return "", "", fmt.Errorf("invalid session id %q", resume)
	}
	kind := agentType
	if kind == "" {
		kind = string(agentexec.FamilyForName(launcher))
		if strings.HasPrefix(launcher, profile.Prefix) {
			kind = agy.AgentName
		}
	}
	if err := modelpool.ValidateModesForAgent(string(agentexec.FamilyForName(kind)), mode, effort); err != nil {
		return "", "", err
	}
	cwd = proto.ExpandHome(cwd, n.home)
	if cwd == "" {
		cwd = n.home
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", "", directoryRefusal(cwd, err)
	}
	return cwd, launcher, nil
}

// A nil stat error here means the path exists but is not a directory.
func directoryRefusal(cwd string, err error) error {
	data := map[string]any{"directory": cwd, "retryable": false}
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, localws.ErrWorkspaceNotDirectory) {
		return sessionexec.Refusal(proto.CodeDirectoryUnavailable, "cannot access start directory", data)
	}
	return sessionexec.Refusal(proto.CodeDirectoryMissing, fmt.Sprintf("directory %s does not exist", cwd), data)
}
