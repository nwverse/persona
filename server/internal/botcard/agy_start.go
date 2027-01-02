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

// agyPurpose is the model purpose the fixed Antigravity launch is applied through.
const agyPurpose = "agent.new"

// agyLauncher is the runtime/host name of the Antigravity companion launch.
const agyLauncher = "agy"

// ErrAgyPinned says ApplyModel rewrote the fixed Antigravity launcher, runtime or host. The launch must not start on the
// substituted runtime; the caller answers with the run-unavailable text.
var ErrAgyPinned = errors.New("the Antigravity launch pin was rewritten")

// AgyUsage is the /agy usage line.
func AgyUsage(l i18n.Lang) string {
	return "/" + agyLauncher + " <" + i18n.T(l, "assistant-feishu_cards.what_to_do") + ">"
}

// PlanAgy runs the read-only checks before an /agy launch and builds its fixed parameters: the resolved reply target's
// computer must exist and be online, and its model catalog must offer an allowed or notice Antigravity runtime. It does
// not change state. A non-empty refusal is the owner-facing answer; when it is empty, device and params are ready for
// Once, ApplyModel and StartAgent.
func PlanAgy(ctx context.Context, l i18n.Lang, data CommandData, rt assistantwire.ChatResolved, task string) (assistantwire.Device, map[string]any, string) {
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
	if err != nil || !slices.ContainsFunc(cat.Choices, agyChoice) {
		return assistantwire.Device{}, nil, agyUnavailable(l)
	}
	return d, map[string]any{
		"host":       proto.HostAgy,
		"launcher":   agyLauncher,
		"runtime":    agyLauncher,
		"machine_id": d.ID,
		"cwd":        proto.ExpandHome(rt.Session.Cwd, d.Home),
		"prompt":     task,
	}, ""
}

func agyChoice(v proto.CombinationVerdict) bool {
	return v.Spec.Runtime == agyLauncher &&
		v.Spec.Channel == proto.NativeChannel(agyLauncher) &&
		(v.Level == proto.CombinationAllowed || v.Level == proto.CombinationNotice)
}

func agyUnavailable(l i18n.Lang) string {
	return i18n.T(l, "assistant-models.err_run_unavailable", i18n.Args{"launcher": "Antigravity"})
}

// VerifyAgyPin checks the parameters still name Antigravity after ApplyModel.
func VerifyAgyPin(params map[string]any) error {
	if params["host"] != proto.HostAgy || params["launcher"] != agyLauncher || params["runtime"] != agyLauncher {
		return ErrAgyPinned
	}
	return nil
}

// ApplyAgyModel applies the agent.new model binding and verifies the fixed Antigravity pin survived. A returned
// ErrAgyPinned is a substitution refusal; any other error is the model application failure itself.
func ApplyAgyModel(ctx context.Context, data CommandData, params map[string]any) error {
	if err := data.ApplyModel(ctx, agyPurpose, params); err != nil {
		return err
	}
	return VerifyAgyPin(params)
}

// agy runs the /agy command for a channel whose answers are text (extension-hosted channels). The built-in Lark bot
// plans with PlanAgy and draws its own started card, so it does not run this method.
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
	device, params, refusal := PlanAgy(ctx, c.l, c.data, rt, task)
	if refusal != "" {
		c.h.Reply(ctx, refusal)
		return nil
	}
	// Claim the message once before the launch, like /start: a redelivery after the checkpoint starts nothing twice.
	if err := c.h.Once(ctx); err != nil {
		return err
	}
	if err := ApplyAgyModel(ctx, c.data, params); err != nil {
		if errors.Is(err, ErrAgyPinned) {
			c.h.Reply(ctx, agyUnavailable(c.l))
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
