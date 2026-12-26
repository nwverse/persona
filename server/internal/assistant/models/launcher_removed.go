package models

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// LaunchersRemovedKey keeps which managed launchers were deleted in Persona, oldest first. A conversation on one of them
// may then go on with the default (removedInstead). A launcher that is only missing from a computer's list has no record.
// Without one (deleted by an older version, dropped, unreadable) nothing is guessed: the message is refused.
const LaunchersRemovedKey = "launchers.removed"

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

func (c *Component) removedLaunchers(ctx context.Context) []removedLauncher {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	var list []removedLauncher
	if _, err := st.Setting(ctx, LaunchersRemovedKey, &list); err != nil {
		c.host.Logf("read the deleted launchers: %v", err)
		return nil
	}
	return slices.DeleteFunc(list, func(r removedLauncher) bool { return r.Name == "" || time.Since(r.At) > removedLauncherKept })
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
// holds removedMu until it is written, in the transaction that deletes them.
func (c *Component) recordRemoved(ctx context.Context, before []StoredLauncher, names []string) []removedLauncher {
	d := c.execDeclStored(WithManagedSnapshot(ctx, before))
	list := slices.DeleteFunc(c.removedLaunchers(ctx), func(r removedLauncher) bool { return slices.Contains(names, r.Name) })
	for _, name := range names {
		r := removedLauncher{Name: name, At: time.Now().UTC(), Profile: d.launcherProfile(name)}
		if slices.ContainsFunc(before, func(l StoredLauncher) bool { return l.Name == name && l.Local }) {
			r.Profile = "" // it signed in as the computer's own does
		}
		list = append(list, r)
	}
	return list[max(0, len(list)-maxRemovedLaunchers):]
}

// storeWithoutLauncher deletes list's launcher i and records it, both or neither. models.Mu is held.
func (c *Component) storeWithoutLauncher(ctx context.Context, list []StoredLauncher, i int) error {
	c.removedMu.Lock()
	defer c.removedMu.Unlock()
	removed := c.recordRemoved(ctx, list, []string{list[i].Name})
	return c.storeManagedAnd(ctx, slices.Delete(list, i, i+1), map[string]any{LaunchersRemovedKey: removed})
}

// forgetRemoved drops the records of launchers a computer has of its own: one that is missing from its list later is not
// deleted. A change under way goes first; the next report comes back to it.
func (c *Component) forgetRemoved(ctx context.Context, reports ...map[string][]proto.Launcher) {
	if !c.removedMu.TryLock() {
		return
	}
	defer c.removedMu.Unlock()
	var lists [][]proto.Launcher
	for _, report := range reports {
		lists = slices.AppendSeq(lists, maps.Values(report))
	}
	list := c.removedLaunchers(ctx)
	kept := slices.DeleteFunc(slices.Clone(list), func(r removedLauncher) bool {
		return slices.ContainsFunc(slices.Concat(lists...), func(l proto.Launcher) bool { return l.Name == r.Name && compat.Source(l.Source) != "persona" })
	})
	if len(kept) < len(list) {
		if err := c.PutSetting(ctx, LaunchersRemovedKey, kept); err != nil {
			c.host.Logf("forget the deleted launchers that are back: %v", err)
		}
	}
}

// launcherRemoved is the record of launcher name, when it was deleted and no managed launcher has the name again.
func (c *Component) launcherRemoved(ctx context.Context, name string) (removedLauncher, bool) {
	if _, known := c.StoredLaunchersKnown(ctx); !known || name == "" || name == "claude" {
		return removedLauncher{}, false
	}
	if _, managed := c.ManagedNamed(ctx, name); managed {
		return removedLauncher{}, false
	}
	list := c.removedLaunchers(ctx)
	i := slices.IndexFunc(list, func(r removedLauncher) bool { return r.Name == name })
	if i < 0 {
		return removedLauncher{}, false
	}
	return list[i], true
}

// autoLeavesProfile is LeavesPrivateProfile for a move the owner did not ask for, also out of the private profile of a
// deleted launcher. A conversation that follows the default (follows) goes where the default is: only a sign-in in that
// profile holds it back, as the computer would refuse the message. Any other counts the launcher as still there.
func (c *Component) autoLeavesProfile(ctx context.Context, from, to ModelPick, follows bool) bool {
	if c.LeavesPrivateProfile(ctx, from, to) {
		return true
	}
	r, removed := c.launcherRemoved(ctx, from.Launcher)
	if !removed || r.Profile == "" || follows {
		return removed && r.Profile == "login"
	}
	return r.Profile != "key" || c.execDeclStored(ctx).launcherProfile(to.Launcher) != "key"
}

// defaultFor is the launcher t's conversation goes to when it goes to its purpose's default: the one that is set, or, for
// a conversation that follows the default and whose launcher was deleted, what stands in for that one now. Deleting a
// launcher (ResetLogicalPick) and a message sent later (removedInstead) both ask here. "" when none can go on with the
// conversation; left names the default when only the private profile is against it.
func (c *Component) defaultFor(ctx context.Context, t segmentTurn, removed bool) (name, left string) {
	name, err := c.settingDefault(ctx, t.purpose, t.exec)
	if err == nil && c.resetTakes(ctx, t, name) {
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

// removedInstead is t's message on the default in place of its launcher, which was deleted without substitutes; nil when
// no default can go on with the conversation (left as defaultFor's).
func (c *Component) removedInstead(ctx context.Context, t segmentTurn) (next map[string]any, left string, err error) {
	name, left := c.defaultFor(ctx, t, true)
	if name == "" {
		return nil, left, nil
	}
	if t.askedModel != "" {
		next, err = c.substituteInstead(ctx, t, name)
		return next, "", err
	}
	next = t.params(false)
	next["launcher"] = name
	if err := PreservePermissionMode(next, func() error { return c.ApplyModel(ctx, t.purpose, next) }); err != nil {
		return nil, "", err
	}
	d, _ := c.host.Device(ctx, t.exec)
	LeaveLauncherNote(ctx, i18n.T(c.host.Lang(ctx), "assistant-start.launcher_swapped", i18n.Args{"launcher": t.cur.Launcher, "machine": textfmt.FirstNonEmpty(d.Name, t.exec), "to": name}))
	c.host.Logf("[%s] launcher %s was deleted, using the default's %s", t.exec, t.cur.Launcher, name)
	return next, "", nil
}

// sideTurn is a message with params to conversation from on machine, which never switched, as a segmentTurn.
func (c *Component) sideTurn(ctx context.Context, machine, purpose string, from proto.Session, params map[string]any) segmentTurn {
	t := segmentTurn{machine: machine, sid: from.SessionID, exec: machine, purpose: purpose, cur: ModelPick{Launcher: from.Launcher}, message: params,
		checkEngine: func(name string) (string, error) { return AssistantKind(c.LauncherAgent(ctx, machine, name)), nil }}
	if from.SourceKind != proto.SourceRuntime {
		t.engine = AssistantKind(proto.SessionEngineAgent(from))
	}
	if model, _ := params["model"].(string); model != sessionPick(from).Model {
		t.askedModel = model
	}
	return t
}
