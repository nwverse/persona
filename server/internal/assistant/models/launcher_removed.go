package models

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// launchersRemovedKey keeps which managed launchers were deleted in Persona, oldest first. A conversation on one of them
// may then go on with the default (removedInstead). A launcher that is only missing from a computer's list has no record.
// Without one (deleted by an older version, dropped, unreadable) nothing is guessed: the message is refused.
const launchersRemovedKey = "launchers.removed"

const (
	maxRemovedLaunchers = 200
	removedLauncherKept = 365 * 24 * time.Hour
)

type removedLauncher struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	// Profile is the private profile its Claude Code conversations live in: "key" for one that every gateway on an API key
	// can resume, "login" for one that holds a sign-in, which the computer resumes on nothing else, "unknown" when nothing
	// says; empty when they live in none.
	Profile string `json:"profile,omitempty"`
}

// removedLaunchers are the records that count now. Content this version can't read is none; err is the store's alone.
func (c *Component) removedLaunchers(ctx context.Context) (list []removedLauncher, err error) {
	var raw json.RawMessage
	st := c.host.Store()
	if st == nil {
		return nil, nil
	}
	if found, err := st.Setting(ctx, launchersRemovedKey, &raw); err != nil || !found {
		return nil, err
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, nil
	}
	return slices.DeleteFunc(list, func(r removedLauncher) bool { return r.Name == "" || time.Since(r.At) > removedLauncherKept }), nil
}

// launcherProfile is removedLauncher.Profile of launcher name in d.
func (d ExecDecl) launcherProfile(name string) string {
	spec, ok := d.switchSpec(ConversationExecution{Launcher: name})
	switch {
	case !ok:
		return "unknown" // an alias its channel no longer made
	case spec.Runtime != "claude" || d.Channels[spec.Channel].Kind != proto.ChannelManaged:
		return ""
	case d.ClaudeOAuthManaged[spec.Channel]:
		return "login"
	}
	return "key"
}

// recordRemoved is the setting with names added, which are being deleted from the managed launchers before. The caller
// holds models.Mu and writes it in the transaction that deletes them.
func (c *Component) recordRemoved(ctx context.Context, before []StoredLauncher, names []string) ([]removedLauncher, error) {
	list, err := c.removedLaunchers(ctx)
	if err != nil {
		return nil, err // written now, it would lose the earlier ones
	}
	list = slices.DeleteFunc(list, func(r removedLauncher) bool { return slices.Contains(names, r.Name) })
	d := c.execDeclStored(WithManagedSnapshot(ctx, before))
	for _, name := range names {
		list = append(list, removedLauncher{Name: name, At: time.Now().UTC(), Profile: d.launcherProfile(name)})
	}
	return list[max(0, len(list)-maxRemovedLaunchers):], nil
}

// storeWithoutLauncher deletes list's launcher i and records it, both or neither. models.Mu is held.
func (c *Component) storeWithoutLauncher(ctx context.Context, list []StoredLauncher, i int) error {
	removed, err := c.recordRemoved(ctx, list, []string{list[i].Name})
	if err != nil {
		return err
	}
	return c.storeManagedAnd(ctx, slices.Delete(list, i, i+1), map[string]any{launchersRemovedKey: removed})
}

// forgetRemoved drops the records of launchers that are back, managed or a computer's own: one that goes missing later
// was not deleted. While a change of the managed launchers is under way it leaves them to the next report.
func (c *Component) forgetRemoved(ctx context.Context, reports ...map[string][]proto.Launcher) {
	if !c.models.Mu.TryLock() {
		return
	}
	defer c.models.Mu.Unlock()
	list, _ := c.removedLaunchers(ctx)
	kept := slices.DeleteFunc(slices.Clone(list), func(r removedLauncher) bool {
		_, back := c.ManagedNamed(ctx, r.Name)
		for _, report := range reports {
			for _, launchers := range report {
				back = back || slices.ContainsFunc(launchers, func(l proto.Launcher) bool { return l.Name == r.Name && compat.Source(l.Source) != "persona" })
			}
		}
		return back
	})
	if len(kept) < len(list) {
		if err := c.PutSetting(ctx, launchersRemovedKey, kept); err != nil {
			c.host.Logf("forget the deleted launchers that are back: %v", err)
		}
	}
}

// launcherRemoved is the record of launcher name, when it was deleted and no managed launcher has the name again.
func (c *Component) launcherRemoved(ctx context.Context, name string) (removedLauncher, bool) {
	if stored, known := c.StoredLaunchersKnown(ctx); !known || name == "" || name == "claude" || slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name }) {
		return removedLauncher{}, false
	}
	list, err := c.removedLaunchers(ctx)
	if err != nil {
		c.host.Logf("read the deleted launchers: %v", err)
	}
	i := slices.IndexFunc(list, func(r removedLauncher) bool { return r.Name == name })
	if i < 0 {
		return removedLauncher{}, false
	}
	return list[i], true
}

// fitOrRemoved is MainChatFitState of name, and whether name was deleted. It is gone then, also when the computer's list
// could not say so, and there is nothing to wait for.
func (c *Component) fitOrRemoved(ctx context.Context, machine, name string) (r MainChatFitResult, removed bool) {
	r = c.MainChatFitState(ctx, machine, name, false)
	if r.Fit == MainChatGone && r.Transient || r.Fit == MainChatFits && !r.Verified {
		if _, removed = c.launcherRemoved(ctx, name); removed {
			r.Fit, r.Transient, r.DiscoveryErr = MainChatGone, true, nil
		}
	}
	return r, removed
}

// autoLeavesProfile is LeavesPrivateProfile for a move the owner did not ask for. A conversation that follows the default
// (follows) goes where the default is, whatever the computer allows. Any other counts a deleted launcher as still there.
func (c *Component) autoLeavesProfile(ctx context.Context, from, to ModelPick, follows bool) bool {
	if leaves := c.LeavesPrivateProfile(ctx, from, to); leaves || follows {
		return leaves
	}
	r, _ := c.launcherRemoved(ctx, from.Launcher)
	return r.Profile != "" && (r.Profile != "key" || c.execDeclStored(ctx).launcherProfile(to.Launcher) != "key")
}

// defaultFor is the launcher t's conversation goes to when it goes to its purpose's default: the one that is set, or, for
// a conversation that follows the default and whose launcher was deleted, what stands in for that one now. Deleting a
// launcher (ResetLogicalPick) and a message sent later (removedInstead) both ask here. "" when none can go on with the
// conversation; left names the default when only the private profile is against it.
func (c *Component) defaultFor(ctx context.Context, t segmentTurn, removed bool) (name, left string) {
	name, err := c.settingDefault(ctx, t.purpose, t.exec)
	stays := !removed && name == t.cur.Launcher && name != "" && !proto.IsExternalLauncher(name)
	if err == nil && (stays || c.resetTakes(ctx, t, name)) {
		return name, ""
	}
	if _, leaves := c.segmentRuns(ctx, t, name); err == nil && leaves {
		left = name
	}
	if removed && t.byDefault {
		b, err := c.DefaultOf(t.purpose).resolve(WithPoolMachine(ctx, t.exec))
		if name, _ = strings.CutPrefix(b.Provider, "launcher."); err == nil && c.resetTakes(ctx, t, name) {
			return name, ""
		}
	}
	return "", left
}

// removedInstead is t's message on the default in place of its launcher, which was deleted; nil when no default can go on
// with the conversation (left as defaultFor's). args are the note's.
func (c *Component) removedInstead(ctx context.Context, t segmentTurn, args i18n.Args) (next map[string]any, left string, err error) {
	if t.byDefault {
		if next, err := c.followedInstead(ctx, t, args); next != nil || err != nil {
			return next, "", err // also what stands in for the default while that can't run
		}
	}
	name, left := c.defaultFor(ctx, t, true)
	if name == "" {
		return nil, left, nil
	}
	t.model, t.effort = "", "" // the default's, as after the move
	next, err = c.substituteInstead(ctx, t, args, name, false)
	return next, "", err
}

// ownedByTask reports whether conversation sid on machine is a task's. It follows the default, also where a follow-up that
// keeps the task's own model says that it does not.
func (c *Component) ownedByTask(ctx context.Context, machine, sid string) bool {
	return slices.ContainsFunc(c.host.TaskViews(ctx), func(t assistantwire.TaskView) bool { return t.RunSessionID == sid && t.RunMachineID == machine })
}

// sideTurn is a message with params to conversation from on machine, which never switched, as a segmentTurn. The model and
// effort in params that are the session's own count as not asked for.
func (c *Component) sideTurn(ctx context.Context, machine, purpose string, from proto.Session, params map[string]any) segmentTurn {
	t := segmentTurn{machine: machine, sid: from.SessionID, exec: machine, purpose: purpose, cur: ModelPick{Launcher: from.Launcher}, message: maps.Clone(params),
		byDefault: c.ownedByTask(ctx, machine, from.SessionID),
		checkEngine: func(name string) (string, error) {
			return AssistantKind(c.LauncherAgent(WithUnhidden(ctx, name), machine, name)), nil
		}}
	if from.SourceKind != proto.SourceRuntime {
		t.engine = AssistantKind(proto.SessionEngineAgent(from))
	}
	own := sessionPick(from)
	if model, _ := params["model"].(string); model != own.Model {
		t.askedModel = model
	}
	if effort, _ := params["effort"].(string); effort == own.Effort {
		delete(t.message, "effort")
	}
	return t
}
