package botcard

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The /agy command starts a fresh, independent Antigravity session on the computer of the message being replied to.
// The reply target supplies only the computer and working directory; its session is never resumed or switched to, and
// the chat is pointed at the new session. Both the built-in Lark bot and extension-hosted channels run the same rules
// here; the channel boundary has already verified the owner's private chat before the command reaches this code.

// agentNewPurpose is the model purpose the fixed runtime launch is applied through.
const agentNewPurpose = "agent.new"

// PinnedRuntime is the fixed host/launcher/runtime identity a vendor command launches with. After ApplyModel the
// params must still name all three, otherwise the model binding rewrote the runtime and the launch is refused. It is a
// value object: construct the named bindings with NewPinnedRuntime and read behavior through the package functions.
type PinnedRuntime struct {
	host        string
	launcher    string
	runtime     string
	displayName string
}

// NewPinnedRuntime defines a catalog-verified runtime pin.
func NewPinnedRuntime(host, launcher, runtime, displayName string) PinnedRuntime {
	return PinnedRuntime{host: host, launcher: launcher, runtime: runtime, displayName: displayName}
}

// AgyRuntime is the Antigravity binding: a native internal/proto runtime whose start host is proto.HostAgy.
var AgyRuntime = NewPinnedRuntime(proto.HostAgy, "agy", "agy", "Antigravity")

// ErrRuntimePinned says ApplyModel rewrote the pinned launcher, runtime or host. The launch must not start on the
// substituted runtime; the caller answers with the run-unavailable text.
var ErrRuntimePinned = errors.New("the pinned runtime launch was rewritten")

// AgyUsage is the /agy usage line.
func AgyUsage(l i18n.Lang) string {
	return "/" + AgyRuntime.launcher + " <" + i18n.T(l, "assistant-feishu_cards.what_to_do") + ">"
}

// PlanPinnedRuntime runs the read-only checks before a pinned runtime launch and builds its fixed parameters: the
// resolved reply target's computer must exist and be online, and its model catalog must offer an allowed or notice
// verdict for the runtime's native channel. It does not change state. A non-empty refusal is the owner-facing answer;
// when it is empty, device and params are ready for Once, ApplyModel and StartAgent.
func PlanPinnedRuntime(ctx context.Context, l i18n.Lang, data CommandData, rt assistantwire.ChatResolved, task string, pinned PinnedRuntime) (assistantwire.Device, map[string]any, string) {
	d, ok := data.Device(ctx, rt.Machine)
	if !ok {
		return assistantwire.Device{}, nil, i18n.T(l, "assistant-feishu_cards.no_such_machine")
	}
	if !d.Online {
		return assistantwire.Device{}, nil, i18n.T(l, "assistant-tasks.route_offline")
	}
	// Read the machine's verdicts without a session or a live model listing. The target session's own model must not
	// gate a fresh independent session on the same computer.
	cat, err := data.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{
		Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: d.ID}, Lang: string(l),
	})
	if err != nil || !slices.ContainsFunc(cat.Choices, func(v proto.CombinationVerdict) bool {
		return v.Spec.Runtime == pinned.runtime &&
			v.Spec.Channel == proto.NativeChannel(pinned.runtime) &&
			(v.Level == proto.CombinationAllowed || v.Level == proto.CombinationNotice)
	}) {
		return assistantwire.Device{}, nil, RuntimeUnavailable(l, pinned)
	}
	return d, map[string]any{
		"host":       pinned.host,
		"launcher":   pinned.launcher,
		"runtime":    pinned.runtime,
		"machine_id": d.ID,
		"cwd":        proto.ExpandHome(rt.Session.Cwd, d.Home),
		"prompt":     task,
	}, ""
}

// RuntimeUnavailable is the owner-facing refusal for a runtime that is unavailable or whose pin was rewritten.
func RuntimeUnavailable(l i18n.Lang, pinned PinnedRuntime) string {
	return i18n.T(l, "assistant-models.err_run_unavailable", i18n.Args{"launcher": pinned.displayName})
}

// VerifyRuntimePin checks the parameters still name the pinned runtime after ApplyModel.
func VerifyRuntimePin(params map[string]any, pinned PinnedRuntime) error {
	if params["host"] != pinned.host || params["launcher"] != pinned.launcher || params["runtime"] != pinned.runtime {
		return ErrRuntimePinned
	}
	return nil
}

// ApplyPinnedModel applies the agent.new model binding and verifies the fixed runtime pin survived. A returned
// ErrRuntimePinned is a substitution refusal; any other error is the model application failure itself.
func ApplyPinnedModel(ctx context.Context, data CommandData, pinned PinnedRuntime, params map[string]any) error {
	if err := data.ApplyModel(ctx, agentNewPurpose, params); err != nil {
		return err
	}
	return VerifyRuntimePin(params, pinned)
}

// agy runs the /agy command for a channel whose answers are text (extension-hosted channels). The built-in Lark bot
// plans with PlanPinnedRuntime and draws its own started card, so it does not run this method.
func (c command) agy(ctx context.Context, task string) error {
	if task == "" {
		c.h.Reply(ctx, AgyUsage(c.l))
		return nil
	}
	var t assistantwire.ChatTarget
	var rt assistantwire.ChatResolved
	haveTarget := false
	if replyHost, ok := c.h.(ReplyTargetHost); ok {
		replyTarget, replyResolved, found, err := replyHost.ReplyTarget(ctx)
		switch {
		case errors.Is(err, ErrCommandAborted):
			return err
		case err != nil:
			// Fail closed: a quoted/thread target that cannot be resolved must not start on the current route.
			c.h.Reply(ctx, i18n.Localize(err, c.l))
			return nil
		case found:
			t, rt, haveTarget = replyTarget, replyResolved, true
		}
	}
	if !haveTarget {
		var err error
		t, rt, err = c.h.Target(ctx)
		switch {
		case errors.Is(err, ErrCommandAborted):
			return err
		case err != nil:
			c.h.Reply(ctx, i18n.Localize(err, c.l))
			return nil
		}
	}
	device, params, refusal := PlanPinnedRuntime(ctx, c.l, c.data, rt, task, AgyRuntime)
	if refusal != "" {
		c.h.Reply(ctx, refusal)
		return nil
	}
	// Claim the message once before the launch, like /start: a redelivery after the checkpoint starts nothing twice.
	if err := c.h.Once(ctx); err != nil {
		return err
	}
	if err := ApplyPinnedModel(ctx, c.data, AgyRuntime, params); err != nil {
		if errors.Is(err, ErrRuntimePinned) {
			c.h.Reply(ctx, RuntimeUnavailable(c.l, AgyRuntime))
		} else {
			c.say(ctx, "cannot_start", i18n.Args{"error": err.Error()})
		}
		return nil
	}
	sess, err := c.data.StartAgent(ctx, device.ID, params)
	if err != nil {
		c.say(ctx, "cannot_start", i18n.Args{"error": textfmt.Clip(oneLine(err.Error()), 200)})
		return nil
	}
	t = assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: device.ID, SessionID: sess.SessionID}
	label, _ := c.data.SessionNamesAs(sess, c.data.UseHerdrTabName(ctx))
	FollowStart(ctx, c.h, t, label+" · "+device.Name)
	if err := c.h.Route(ctx, t); err != nil {
		return err
	}
	c.h.Reply(ctx, strings.ReplaceAll(c.text("started_body", i18n.Args{"machine": device.Name, "dir": sess.Cwd}), "**", ""))
	return nil
}
