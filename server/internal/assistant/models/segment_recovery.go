package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// segmentTurn is a send of switched conversation sid on machine that names no launcher: its active segment runs cur on
// engine, on computer exec. checkEngine says which engine another launcher runs there.
type segmentTurn struct {
	machine, sid, exec string
	purpose, engine    string
	cur                ModelPick
	checkEngine        func(string) (string, error)

	message             map[string]any // the call's params, never changed here
	askedModel          string         // the model the message names
	model, effort, mode string         // the segment's
	follows             bool           // the conversation follows purpose's default: neither it nor the message has a model of its own
}

// params are t's message for another launcher: on the segment's model and effort where the message names none, an effort
// with its own model only, or on neither (own false).
func (t segmentTurn) params(own bool) map[string]any {
	next := maps.Clone(t.message)
	delete(next, "launcher")
	delete(next, "model")
	if own {
		next["model"] = cmp.Or(t.askedModel, t.model)
		if e, _ := next["effort"].(string); strings.TrimSpace(e) == "" && t.effort != "" && (t.askedModel == "" || t.askedModel == t.model) {
			next["effort"] = t.effort
		}
	}
	if m, _ := next["permission_mode"].(string); m == "" && t.mode != "" {
		next["permission_mode"] = t.mode
	}
	return next
}

// segmentInstead is what t's message is sent with when the segment's launcher can't take it, nil when it goes there. The
// segment keeps its launcher, so a later message goes back to it. A launcher that can't be used is one of two things:
//
//   - The default the conversation follows: the message goes where one that never switched goes, to the default's backup,
//     role fallback or another member of it (defaultInstead).
//   - Any other launcher the computer doesn't list: recoverSegmentLauncher.
//
// While the managed launchers can't be read nothing says that one of them is gone, nor which private profile the
// conversation is in.
func (c *Component) segmentInstead(ctx context.Context, t segmentTurn) (map[string]any, error) {
	if t.cur.Launcher == "" || proto.IsExternalLauncher(t.cur.Launcher) || t.checkEngine == nil {
		return nil, nil
	}
	if _, known := c.StoredLaunchersKnown(ctx); !known {
		return nil, nil
	}
	if t.follows {
		_, pinned := c.DirectionModelPin(ctx, t.sid)
		t.follows = !pinned // a pinned direction lead follows no default
	}
	if t.follows && c.runsDefault(ctx, t) {
		if next, err := c.defaultInstead(ctx, t, c.DefaultOf(t.purpose)); next != nil || err != nil {
			return next, err
		}
	}
	return c.recoverSegmentLauncher(ctx, t)
}

// segmentRuns reports whether launcher name can go on with t's segment: another launcher of the same engine, no runtime
// adapter's (another process's transcript), and in the same private profile. leaves says only the profile is against it.
func (c *Component) segmentRuns(ctx context.Context, t segmentTurn, name string) (ok, leaves bool) {
	if name == "" || name == t.cur.Launcher || proto.IsExternalLauncher(name) || t.checkEngine == nil || c.LauncherRuntimeSource(ctx, t.exec, name) != "" {
		return false, false
	}
	if e, err := t.checkEngine(name); err != nil || e != t.engine {
		return false, false
	}
	leaves = c.LeavesPrivateProfile(ctx, t.cur, ModelPick{Launcher: name})
	return !leaves, leaves
}

// segmentLauncherRemoved reports whether the launcher of t's segment was just removed or disabled (RemovedLauncherPrune)
// and the conversation has to move: no managed launcher of the name is left, and the owner configured no substitutes for
// it. Those are for the next send to take, in their order (recoverSegmentLauncher).
func (c *Component) segmentLauncherRemoved(ctx context.Context, t segmentTurn) bool {
	name := t.cur.Launcher
	if !RemovedLauncherPrune(ctx) || name == "" || name == "claude" || proto.IsExternalLauncher(name) {
		return false
	}
	if _, managed := c.ManagedOn(ctx, t.exec, name); managed {
		return false // still configured: out of scope and own service stay explicit refusals
	}
	_, substitutes := c.LauncherRecovery(ctx, t.exec, name)
	return len(substitutes) == 0
}

// resetTakes reports whether clearing the pick of t's conversation may write launcher name. One that follows the default
// goes to a runtime adapter's launcher of its engine too, as the setting says.
func (c *Component) resetTakes(ctx context.Context, t segmentTurn, name string, follows bool) bool {
	if name == "" || name == t.cur.Launcher || proto.IsExternalLauncher(name) || t.checkEngine == nil || c.ModelPickRefusal(ctx, t.exec, name, c.host.Lang(ctx), false) != nil {
		return false
	}
	if !follows {
		ok, _ := c.segmentRuns(ctx, t, name)
		return ok
	}
	e, err := t.checkEngine(name)
	return err == nil && e == t.engine && !c.LeavesPrivateProfile(ctx, t.cur, ModelPick{Launcher: name}) // else a transcript name can't resume
}

// settingDefault is the launcher purpose is set to on machine, a composite's (kind "fallback") as the member it runs now.
func (c *Component) settingDefault(ctx context.Context, purpose, machine string) (string, error) {
	b, err := c.ResolveModel(ctx, purpose)
	if err != nil {
		return "", err
	}
	if member, composite, err := c.resolveFallbackLauncherBinding(ctx, purpose, machine, b); err != nil {
		return "", err
	} else if composite {
		b = member
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	return name, nil
}

// runsDefault reports whether t's segment runs what its purpose is set to: that launcher, or a member of that composite
// that can't run now. While the member runs, it may be the owner's pick. An execution pool picks for the purpose itself.
func (c *Component) runsDefault(ctx context.Context, t segmentTurn) bool {
	b, err := c.ResolveModel(ctx, t.purpose)
	if err != nil || c.PurposeLaunchPool(ctx, t.purpose) != "" {
		return false
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	if name == t.cur.Launcher {
		return true
	}
	if !slices.ContainsFunc(fallback.Expand(managedLaunchersOf(c.StoredLaunchers(ctx)), name, "", ""), func(m proto.FallbackTarget) bool {
		return m.Provider == LauncherProvider(t.cur.Launcher)
	}) {
		return false
	}
	_, bad := c.LauncherUnusable(ctx, t.exec, t.cur.Launcher)
	return bad || c.MainChatFitState(ctx, t.exec, t.cur.Launcher, false).Fit == MainChatGone
}

// defaultInstead is t's message on what def runs on right now, nil when that is the segment's own launcher or can't go on
// with the segment.
func (c *Component) defaultInstead(ctx context.Context, t segmentTurn, def *Default) (map[string]any, error) {
	b, err := def.resolve(WithPoolMachine(ctx, t.exec))
	if err != nil {
		return nil, nil
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	if ok, _ := c.segmentRuns(ctx, t, name); !ok || c.ModelPickRefusal(ctx, t.exec, name, c.host.Lang(ctx), false) != nil {
		return nil, nil
	}
	next := t.params(false)
	if err := PreservePermissionMode(next, func() error { return def.Apply(WithPoolMachine(ctx, t.exec), next) }); err != nil {
		return nil, err
	}
	return next, nil
}

// recoverSegmentLauncher is finishConversationModel for t: when the computer doesn't list the segment's launcher, it looks
// again for the recovery time, then takes the first of the substitutes the owner configured that can go on with the
// segment, or else the default the conversation follows. With none, nothing is sent and the error says why. Neither, when
// the launcher is there, or nothing proves that it is not (the computer's list can't be read), or it is a managed one that
// can't run there, which the send itself refuses in its own words, or the conversation is on its way to another launcher.
// Only the first message waits, when the conversation then runs on another launcher.
func (c *Component) recoverSegmentLauncher(ctx context.Context, t segmentTurn) (map[string]any, error) {
	name, machine := t.cur.Launcher, t.exec
	wait, substitutes := c.LauncherRecovery(ctx, machine, name)
	if _, managed := c.ManagedOn(ctx, machine, name); managed && len(substitutes) == 0 {
		return nil, nil
	}
	r := c.MainChatFitState(ctx, machine, name, false)
	if r.Fit != MainChatGone {
		return nil, nil
	}
	if switching, _ := c.conversationMoving(t.machine, t.sid); switching {
		return nil, nil
	}
	def := c.DefaultOf(t.purpose)
	missing := r.Transient // else out of scope
	if missing && wait > 0 && !c.ranInstead(ctx, t, def, substitutes) {
		c.host.Logf("[%s] switched conversation's launcher %s is missing; refreshing discovery for up to %s", machine, name, wait)
		r = c.WaitMainChatLauncher(ctx, machine, name, wait)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if switching, segment := c.conversationMoving(t.machine, t.sid); switching {
			return nil, nil
		} else if segment != "" && segment != name {
			return nil, c.host.LogicalRefusal(ctx, "segment_clear_epoch_changed")
		}
		if r.Fit != MainChatGone || r.DiscoveryErr != nil {
			return nil, nil
		}
	}
	launchers := r.Launchers
	if !missing {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		launchers, _ = c.AssistantLaunchers(cctx, machine)
		cancel()
	}
	to, left := c.segmentSubstitute(ctx, t, launchers, substitutes)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if to != "" {
		next := t.params(true)
		if err := PreservePermissionMode(next, func() error {
			_, err := c.runInstead(ctx, machine, t.purpose, name, to, true, next)
			return err
		}); err != nil {
			return nil, err
		}
		return next, nil
	}
	d, _ := c.host.Device(ctx, machine)
	args := i18n.Args{"launcher": name, "machine": textfmt.FirstNonEmpty(d.Name, machine)}
	if t.follows {
		if next, err := c.defaultInstead(ctx, t, def); err != nil {
			return nil, err
		} else if next != nil {
			args["to"] = next["launcher"]
			LeaveLauncherNote(ctx, i18n.T(c.host.Lang(ctx), "assistant-start.launcher_swapped", args))
			return next, nil
		}
	}
	if !missing {
		return nil, nil
	}
	if left != "" {
		args["to"] = left
		return nil, i18n.Err("assistant-start.launcher_substitute_leaves_profile", args)
	}
	return nil, i18n.Err("assistant-start.launcher_no_substitute", args)
}

// ranInstead reports whether t's conversation last ran on one of substitutes, or on the default def it follows, in place
// of the segment's launcher: an earlier message waited for that already.
func (c *Component) ranInstead(ctx context.Context, t segmentTurn, def *Default, substitutes []string) bool {
	row, known := c.host.Session(ctx, t.machine, t.sid)
	if !known || row.Launcher == "" || row.Launcher == t.cur.Launcher {
		return false
	}
	if slices.Contains(substitutes, row.Launcher) {
		return true
	}
	if !t.follows {
		return false
	}
	b, err := def.resolve(WithPoolMachine(ctx, t.exec))
	return err == nil && b.Provider == LauncherProvider(row.Launcher)
}

// conversationMoving reports whether a switch of conversation sid on machine is on its way: a message waits for it in the
// queue, and then runs on the switch's launcher whatever it names. launcher is the active segment's, "" for a conversation
// that never switched.
func (c *Component) conversationMoving(machine, sid string) (switching bool, launcher string) {
	rows, _, err := c.host.LogicalIndex()
	if err != nil {
		return false, ""
	}
	for _, lc := range rows {
		if lc.SessionID != sid || lc.Deleted || !c.host.SameMachine(lc.MachineID, machine) {
			continue
		}
		if a, ok := lc.Active(); ok && a.Ordinal > 1 {
			launcher = a.Launcher
		}
		return lc.Switch != nil && lc.Switch.Phase != "active", launcher
	}
	return false, ""
}

// segmentSubstitute is the first of names, in the owner's order, that can go on with t's segment: listed on its computer,
// healthy, and segmentRuns. left names the first passed over for its private profile alone.
func (c *Component) segmentSubstitute(ctx context.Context, t segmentTurn, launchers []assistantwire.ConfiguredLauncher, names []string) (to, left string) {
	for _, n := range names {
		if !slices.ContainsFunc(launchers, func(l assistantwire.ConfiguredLauncher) bool {
			return l.Name == n && l.Source != proto.ExternalLauncherSource
		}) {
			continue
		}
		if _, bad := c.LauncherUnusable(ctx, t.exec, n); bad {
			continue
		}
		ok, leaves := c.segmentRuns(ctx, t, n)
		if ok {
			return n, left
		}
		if leaves {
			left = cmp.Or(left, n)
		}
	}
	return "", left
}
