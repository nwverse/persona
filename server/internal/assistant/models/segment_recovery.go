package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// segmentSend is p as the active segment sends it: its launcher, and its model, effort and permission mode where the
// message names none. An effort goes with its own model only.
func segmentSend(p map[string]any, launcher, askedModel, model, effort, mode string) map[string]any {
	next := maps.Clone(p)
	next["launcher"] = launcher
	next["model"] = cmp.Or(askedModel, model)
	if e, _ := next["effort"].(string); strings.TrimSpace(e) == "" && effort != "" && (askedModel == "" || askedModel == model) {
		next["effort"] = effort
	}
	if m, _ := next["permission_mode"].(string); m == "" && mode != "" {
		next["permission_mode"] = mode
	}
	return next
}

// segmentTurn is a send of switched conversation sid on machine that names no launcher: its active segment runs cur on
// engine, on computer exec. checkEngine says which engine another launcher runs there.
type segmentTurn struct {
	machine, sid, exec string
	purpose, engine    string
	cur                ModelPick
	checkEngine        func(string) (string, error)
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

// segmentDefault is the launcher def resolves to on t's computer, when it can go on with t's segment there.
func (c *Component) segmentDefault(ctx context.Context, t segmentTurn, def *Default) (string, bool) {
	b, err := def.resolve(WithPoolMachine(ctx, t.exec))
	if err != nil {
		return "", false
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	if ok, _ := c.segmentRuns(ctx, t, name); !ok || c.ModelPickRefusal(ctx, t.exec, name, c.host.Lang(ctx), false) != nil {
		return "", false
	}
	return name, true
}

// standInForDefault puts the backup of t's purpose default on params while that default can't run (not listed, or over its
// limit), as a conversation that never switched gets it. The segment runs on the default itself and keeps it: the next
// send goes back once it runs again. A pinned direction lead follows no default.
func (c *Component) standInForDefault(ctx context.Context, t segmentTurn, params map[string]any) (swapped bool, err error) {
	if _, pinned := c.DirectionModelPin(ctx, t.sid); pinned {
		return false, nil
	}
	if _, known := c.StoredLaunchersKnown(ctx); !known {
		return false, nil // the default may be one of the managed launchers that can't be read now
	}
	if b, err := c.ResolveModel(ctx, t.purpose); err != nil || b.Provider != LauncherProvider(t.cur.Launcher) {
		return false, nil
	}
	def := c.DefaultOf(t.purpose)
	if _, err := def.resolve(WithPoolMachine(ctx, t.exec)); err != nil || def.sel.fallbackLabel == "" {
		return false, nil // the default itself, or an execution pool's candidate
	}
	if _, ok := c.segmentDefault(ctx, t, def); !ok {
		return false, nil
	}
	delete(params, "launcher")
	delete(params, "model")
	err = PreservePermissionMode(params, func() error { return def.Apply(WithPoolMachine(ctx, t.exec), params) })
	return err == nil, err
}

// recoverSegmentLauncher is finishConversationModel for a switched conversation's send that names no launcher, when the
// computer doesn't list the segment's (#11839): it looks again for the recovery time, then takes the first of the
// substitutes the owner configured that runs the segment's engine and keeps its private profile. swapped says params are
// resolved for that one and ready to go. With none, nothing is sent and the error says why. Neither: the launcher is
// there, or nothing proves that it is not (the managed launchers or the computer's list can't be read), or it is out of
// the computer's scope, which the send itself refuses in its own words. The segment keeps its own launcher and goes back to
// it once the computer lists it again; until then only the first send waits.
func (c *Component) recoverSegmentLauncher(ctx context.Context, t segmentTurn, params map[string]any) (swapped bool, err error) {
	name, machine := t.cur.Launcher, t.exec
	if name == "" || proto.IsExternalLauncher(name) || t.checkEngine == nil {
		return false, nil
	}
	if _, known := c.StoredLaunchersKnown(ctx); !known {
		return false, nil
	}
	r := c.MainChatFitState(ctx, machine, name, false)
	if r.Fit != MainChatGone {
		return false, nil
	}
	wait, substitutes := c.LauncherRecovery(ctx, machine, name)
	missing := r.Transient // else out of scope
	if missing && wait > 0 && !c.segmentRanOn(ctx, t, substitutes) {
		c.host.Logf("[%s] switched conversation's launcher %s is missing; refreshing discovery for up to %s", machine, name, wait)
		r = c.WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.Fit != MainChatGone || r.DiscoveryErr != nil {
		return false, nil
	}
	launchers := r.Launchers
	if launchers == nil && !missing && len(substitutes) > 0 {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		launchers, _ = c.AssistantLaunchers(WithLauncherRefresh(cctx), machine)
		cancel()
	}
	to, left := c.segmentSubstitute(ctx, t, launchers, substitutes)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if to != "" {
		err := PreservePermissionMode(params, func() error {
			_, err := c.runInstead(ctx, machine, t.purpose, name, to, true, params)
			return err
		})
		return err == nil, err
	}
	if !missing {
		return false, nil
	}
	d, _ := c.host.Device(ctx, machine)
	args := i18n.Args{"launcher": name, "machine": textfmt.FirstNonEmpty(d.Name, machine)}
	if left != "" {
		args["to"] = left
		return false, i18n.Err("assistant-start.launcher_substitute_leaves_profile", args)
	}
	return false, i18n.Err("assistant-start.launcher_no_substitute", args)
}

// segmentRanOn reports whether the segment's session last ran on one of names: an earlier send waited for its launcher
// already.
func (c *Component) segmentRanOn(ctx context.Context, t segmentTurn, names []string) bool {
	conv, err := c.host.LogicalPickConversation(ctx, t.machine, t.sid)
	if err != nil || conv == nil {
		return false
	}
	a, ok := conv.Active()
	if !ok {
		return false
	}
	row, known := c.host.Session(ctx, t.exec, a.SessionID)
	return known && slices.Contains(names, row.Launcher)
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
