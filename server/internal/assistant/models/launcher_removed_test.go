package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func removedFixture(t *testing.T) (*Component, *serviceHost, *platformtest.MemStore) {
	t.Helper()
	f, st := newFakeHub().withMachine(), &platformtest.MemStore{}
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "shell", Source: "zshrc", Agent: "claude"}}
	c := newServiceOn(t, f, st)
	putLaunchers(t, c,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-key", Agent: "claude", BaseURL: "https://key.example", APIKey: "example-key"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-login", Agent: "claude", BaseURL: "https://login.example"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", BaseURL: "https://codex.example", APIKey: "example-key"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "local", Agent: "claude", Local: true}})
	return c, f, st
}

func deleteManaged(t *testing.T, c *Component, name string) {
	t.Helper()
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	list, err := c.ReadStoredLaunchers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.storeWithoutLauncher(t.Context(), list, slices.IndexFunc(list, func(l StoredLauncher) bool { return l.Name == name })); err != nil {
		t.Fatal(err)
	}
}

func isRemoved(t *testing.T, c *Component, name string) bool {
	t.Helper()
	_, ok := c.launcherRemoved(t.Context(), name)
	return ok
}

// Deleting a launcher records it, with what could resume the private profile its conversations live in.
func TestDeletedLauncherIsRecorded(t *testing.T) {
	c, _, _ := removedFixture(t)
	for name, profile := range map[string]string{"gw-key": "key", "gw-login": "login", "cx": "", "local": ""} {
		if isRemoved(t, c, name) {
			t.Fatalf("%s counts as deleted before it is", name)
		}
		deleteManaged(t, c, name)
		if r, ok := c.launcherRemoved(t.Context(), name); !ok || r.Profile != profile || time.Since(r.At) > time.Minute {
			t.Errorf("%s: recorded %+v %v, want the profile %q", name, r, ok, profile)
		}
	}
	if isRemoved(t, c, "shell") || isRemoved(t, c, "never-there") || isRemoved(t, c, "claude") {
		t.Error("a launcher nobody deleted counts as deleted")
	}
}

// The deletion and its record are written together or not at all.
func TestDeletedLauncherAndItsRecordAreOneWrite(t *testing.T) {
	c, _, st := removedFixture(t)
	st.FailPuts(errors.New("the store refuses writes"))
	c.models.Mu.Lock()
	list, _ := c.ReadStoredLaunchers(t.Context())
	err := c.storeWithoutLauncher(t.Context(), list, 0)
	c.models.Mu.Unlock()
	st.FailPuts(nil)
	records, _ := c.removedLaunchers(t.Context())
	if _, there := c.ManagedNamed(t.Context(), "gw-key"); err == nil || !there || len(records) != 0 {
		t.Fatalf("after a failed deletion (%v): still managed %v, recorded %v", err, there, records)
	}
}

// A deletion that can't read the earlier records fails: written over, they would be lost.
func TestDeletionKeepsTheEarlierRecords(t *testing.T) {
	c, _, st := removedFixture(t)
	deleteManaged(t, c, "gw-key")
	st.FailKey(launchersRemovedKey, errors.New("unreadable now"))
	c.models.Mu.Lock()
	list, _ := c.ReadStoredLaunchers(t.Context())
	err := c.storeWithoutLauncher(t.Context(), list, 0)
	c.models.Mu.Unlock()
	st.FailKey(launchersRemovedKey, nil)
	if err == nil || !isRemoved(t, c, "gw-key") {
		t.Fatalf("deleted with the records unreadable (%v), the earlier record there: %v", err, isRemoved(t, c, "gw-key"))
	}
}

// The record is bounded in number and time. What falls out of it is refused later, not moved.
func TestRemovedLaunchersAreBounded(t *testing.T) {
	ctx := t.Context()
	c, _, _ := removedFixture(t)
	names := make([]string, maxRemovedLaunchers+1)
	for i := range names {
		names[i] = fmt.Sprintf("gone-%d", i)
	}
	list, err := c.recordRemoved(ctx, nil, names)
	if err != nil || len(list) != maxRemovedLaunchers || list[0].Name != "gone-1" || list[len(list)-1].Name != names[len(names)-1] {
		t.Fatalf("kept %d from %s to %s, want the newest %d", len(list), list[0].Name, list[len(list)-1].Name, maxRemovedLaunchers)
	}
	day := 24 * time.Hour
	if err := c.PutSetting(ctx, launchersRemovedKey, []removedLauncher{{Name: "old", At: time.Now().Add(-366 * day)}, {Name: "recent", At: time.Now().Add(-364 * day)}}); err != nil {
		t.Fatal(err)
	}
	if isRemoved(t, c, "old") || !isRemoved(t, c, "recent") {
		t.Fatal("a record counts for a year")
	}
	if list, err := c.recordRemoved(ctx, nil, []string{"recent"}); err != nil || len(list) != 1 || time.Since(list[0].At) > time.Minute {
		t.Fatalf("deleted twice: %+v, want its last deletion alone", list)
	}
}

// Content this version cannot read is no record, and a field it does not know is left aside.
func TestRemovedLaunchersReadWhatOtherVersionsWrote(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	for raw, want := range map[string]bool{
		`{"own":true}`: false, `[]`: false, `null`: false, `[{"name":"own","at":"soon"}]`: false, `[{"at":"` + now + `"}]`: false,
		`[{"name":"own","at":"` + now + `","reason":"later"}]`: true,
	} {
		c, _, st := removedFixture(t)
		st.SetRaw(launchersRemovedKey, []byte(raw))
		if got := isRemoved(t, c, "own"); got != want {
			t.Errorf("%s: deleted %v, want %v", raw, got, want)
		}
		deleteManaged(t, c, "gw-key")
		if !isRemoved(t, c, "gw-key") {
			t.Errorf("%s keeps a later deletion from being recorded", raw)
		}
	}
	c, _, st := removedFixture(t)
	deleteManaged(t, c, "gw-key")
	st.FailKey(launchersRemovedKey, errors.New("unreadable now"))
	if isRemoved(t, c, "gw-key") {
		t.Error("a record that can't be read counts")
	}
}

// Back to an older version and up again: the managed launchers decide over the record, which the older version leaves
// alone, and so does a launcher the computer has of its own.
func TestRemovedLaunchersAfterAnOlderVersion(t *testing.T) {
	again := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-key", Agent: "claude", BaseURL: "https://key.example", APIKey: "example-key"}}
	c, _, _ := removedFixture(t)
	deleteManaged(t, c, "gw-key")
	putLaunchers(t, c, again) // the older version adds it again
	if isRemoved(t, c, "gw-key") {
		t.Error("a launcher that is managed again counts as deleted")
	}
	putLaunchers(t, c) // and deletes it, with everything else
	if !isRemoved(t, c, "gw-key") || isRemoved(t, c, "gw-login") {
		t.Error("deleted by the older version: only the earlier record counts")
	}
}

func TestRemovedLauncherTheComputerHasIsForgotten(t *testing.T) {
	own := proto.Launcher{Name: "gw-key", Source: "zshrc", Agent: "claude"}
	refresh := func(c *Component, f *serviceHost, list ...proto.Launcher) {
		f.mu.Lock()
		f.launcherList = append([]proto.Launcher{{Name: "claude"}}, list...)
		f.mu.Unlock()
		c.ZshrcLaunchers(context.Background(), true)
	}
	t.Run("while this version runs", func(t *testing.T) {
		c, f, _ := removedFixture(t)
		deleteManaged(t, c, "gw-key")
		refresh(c, f, proto.Launcher{Name: "gw-key", Source: "persona", Agent: "claude"}) // the computer has not heard yet
		if !isRemoved(t, c, "gw-key") {
			t.Fatal("the deleted launcher itself, still reported, takes its record away")
		}
		refresh(c, f, own)
		refresh(c, f)
		if isRemoved(t, c, "gw-key") {
			t.Fatal("the computer's own launcher counts as deleted once it is missing from the list")
		}
	})
	t.Run("managed again", func(t *testing.T) {
		c, f, _ := removedFixture(t)
		deleteManaged(t, c, "gw-key")
		putLaunchers(t, c, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-key", Agent: "claude", BaseURL: "https://key.example", APIKey: "example-key"}})
		refresh(c, f)
		putLaunchers(t, c) // gone without a deletion: an extension's launcher between two of its reports
		if isRemoved(t, c, "gw-key") {
			t.Fatal("a launcher that was managed again counts as deleted by the earlier record")
		}
	})
	t.Run("reported to an older version", func(t *testing.T) {
		c, f, st := removedFixture(t)
		deleteManaged(t, c, "gw-key")
		if err := st.PutSetting(t.Context(), LaunchersZshrcKey, map[string][]proto.Launcher{"server": {own}}); err != nil {
			t.Fatal(err)
		}
		c = newServiceOn(t, f, st)
		refresh(c, f)
		if isRemoved(t, c, "gw-key") {
			t.Fatal("the computer's own launcher, last reported to the older version, counts as deleted")
		}
	})
}

// Deleting a channel records its launchers.
func TestDeletedChannelRecordsItsLaunchers(t *testing.T) {
	c, _, st := removedFixture(t)
	if err := st.PutSetting(t.Context(), ExecChannelsKey, []StoredChannel{{Name: "corp", BaseURL: "https://corp.example", KeySealed: "sealed",
		Endpoints:  []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
		AliasNames: []ChannelAliasName{{Runtime: "claude", Name: "corp-claude"}, {Runtime: "codex", Name: "corp-codex-legacy"}}}}); err != nil {
		t.Fatal(err)
	}
	c = newServiceOn(t, c.host.(*serviceHost), st)
	if err := c.deleteChannel(t.Context(), "corp", nil); err != nil {
		t.Fatal(err)
	}
	for name, profile := range map[string]string{"corp-claude": "key", "corp-codex-legacy": "unknown"} {
		if r, ok := c.launcherRemoved(t.Context(), name); !ok || r.Profile != profile {
			t.Errorf("%s: recorded %+v %v, want the profile %q", name, r, ok, profile)
		}
	}
}

// afterRemoval is one conversation on "own", a gateway that was deleted, and what its next message may go to.
type afterRemoval struct {
	profile     string // own's
	follows     bool
	task        bool   // a task's, and the message a follow-up that keeps the task's own model: it does not say that it follows
	model       string // the segment's
	def, backup string
	defModel    string
	limited     bool // the default is over its limit
	substitutes []string
	silent      bool // the computer lists no launchers of its own
}

func (tc afterRemoval) component(t *testing.T) *Component {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	if !tc.silent {
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "shell", Source: "zshrc", Agent: "claude"}, proto.Launcher{Name: "cx", Source: "zshrc", Agent: "codex"})
	}
	if tc.substitutes != nil {
		f.hello.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {Fallbacks: map[string][]string{"own": tc.substitutes}}}
	}
	gateway := func(name, key string) StoredLauncher {
		return StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Agent: "claude", BaseURL: "https://" + name + ".example", APIKey: key}}
	}
	st := &platformtest.MemStore{}
	record := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + tc.def, Model: tc.defModel}}
	if tc.backup != "" {
		record.Fallbacks = &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher." + tc.backup}}
	}
	for key, v := range map[string]any{ModelRecordKey("assistant"): record, LaunchersManagedKey: []StoredLauncher{gateway("own", "example-key"), gateway("gw-key", "example-key"), gateway("gw-login", "")}} {
		if err := st.PutSetting(t.Context(), key, v); err != nil {
			t.Fatal(err)
		}
	}
	c := newServiceOn(t, f, st)
	sh := segmentHost{resetHost: resetHost{profileHost{f}}, task: tc.task}
	c.host = sh
	c.logicalHistoryFn = func() LogicalHistoryCollaborator { return sh }
	c.scheduleFn = func() ScheduleCollaborator { return sh }
	if tc.limited {
		for i, reply := range []string{"reply-1", "reply-2"} { // one alone does not count
			c.PurposeHealthState().RecordObservedFailure(PurposeHealthKey{Purpose: "assistant", Provider: "launcher." + tc.def, Model: tc.defModel},
				assistantwire.PurposeFailureRateLimit, "upstream rate limited (429)", reply, time.Now().Add(time.Duration(i-1)*5*time.Second), nil)
		}
	}
	deleteManaged(t, c, "own")
	if err := st.PutSetting(t.Context(), launchersRemovedKey, []removedLauncher{{Name: "own", At: time.Now(), Profile: tc.profile}}); err != nil {
		t.Fatal(err)
	}
	return c
}

func afterRemovalEngine(name string) (string, error) {
	if name == "cx" {
		return "codex", nil
	}
	return "claude", nil
}

// next is the launcher the next message goes to while the segment runs launcher with model and effort, "" when it is
// refused, and what it is sent with.
func (tc afterRemoval) next(t *testing.T, c *Component, launcher, model, effort string) (to string, p map[string]any) {
	t.Helper()
	p = map[string]any{"text": "continue"}
	_, _, err := c.ApplyLogicalSegmentDefault(t.Context(), "assistant", "server", "chat", "server",
		launcher, "claude", "claude", launcher, model, effort, "plan", "", "", false, tc.follows, p, afterRemovalEngine)
	if err != nil {
		return "", nil
	}
	to, _ = p["launcher"].(string)
	return to, p
}

// want is where the next message goes, by the rule alone.
func (tc afterRemoval) want() string {
	listed := func(n string) bool { return n != "away" && !(tc.silent && (n == "shell" || n == "cx")) }
	goesOn := func(n string) bool {
		return n != "" && n != "cx" && listed(n) && (tc.profile == "" || tc.profile != "login" && (tc.follows || tc.task) || tc.profile == "key" && n == "gw-key")
	}
	if tc.follows || tc.task {
		now := tc.def // what the default runs on now
		if tc.backup != "" && listed(tc.backup) && (tc.limited || !listed(tc.def)) {
			now = tc.backup
		}
		for _, n := range []string{now, tc.def} {
			if goesOn(n) {
				return n
			}
		}
	} else if len(tc.substitutes) == 0 && goesOn(tc.def) {
		return tc.def
	}
	if i := slices.IndexFunc(tc.substitutes, goesOn); i >= 0 {
		return tc.substitutes[i]
	}
	return ""
}

// Whatever is set up, a message goes to the same launcher whether deleting its conversation's launcher moved the
// conversation or the message is the first to ask, and only where the rule lets it.
func TestAfterRemovalBothWaysAgree(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tc := afterRemoval{
			profile:     rapid.SampledFrom([]string{"", "key", "login", "unknown"}).Draw(rt, "profile"),
			follows:     rapid.Bool().Draw(rt, "follows"),
			task:        rapid.Bool().Draw(rt, "task"),
			model:       rapid.SampledFrom([]string{"", "m"}).Draw(rt, "model"),
			defModel:    rapid.SampledFrom([]string{"", "m-default"}).Draw(rt, "default model"),
			def:         rapid.SampledFrom([]string{"claude", "shell", "cx", "gw-key", "gw-login", "away"}).Draw(rt, "default"),
			backup:      rapid.SampledFrom([]string{"", "shell", "cx", "gw-key"}).Draw(rt, "backup"),
			limited:     rapid.Bool().Draw(rt, "limited"),
			substitutes: rapid.SampledFrom([][]string{nil, {"shell"}, {"cx", "gw-key"}, {"gw-login", "gw-key"}}).Draw(rt, "substitutes"),
		}
		if tc.def == tc.backup {
			tc.backup = ""
		}
		c := tc.component(t)
		later, with := tc.next(t, c, "own", tc.model, "high")
		moved := c.ResetLogicalPick(withRemovedLauncherPrune(t.Context()), "assistant", tc.follows || tc.task, "server", "server", "own", "claude", "claude", "own", afterRemovalEngine).Launcher
		model, effort := tc.model, "high"
		if moved != "own" || tc.follows || tc.task {
			model, effort = "", "" // the move clears them
		}
		atOnce, withAtOnce := tc.next(t, c, moved, model, effort)
		if later != tc.want() {
			rt.Fatalf("%+v: on %q, want %q", tc, later, tc.want())
		}
		if tc.limited && (strings.HasPrefix(tc.def, "gw-") || !tc.follows) && moved == tc.def && atOnce == tc.def && later == tc.backup {
			return // once moved, it does not leave a gateway's private profile for the backup, nor does a follow-up go there
		}
		if atOnce != later {
			rt.Fatalf("%+v: moved to %s, then on %q; asked later, on %q", tc, moved, atOnce, later)
		}
		same := func(key string) bool {
			return fmt.Sprint(cmp.Or(with[key], any(""))) == fmt.Sprint(cmp.Or(withAtOnce[key], any("")))
		}
		if moved != "own" && (!same("model") || !same("effort") || !same("permission_mode")) {
			rt.Fatalf("%+v: moved, it is sent with %v; asked later, with %v", tc, withAtOnce, with)
		}
	})
}

// A computer that lists no launchers of its own can't say that one is missing. The record does.
func TestRemovedLauncherWithoutAComputersList(t *testing.T) {
	tc := afterRemoval{profile: "key", follows: true, def: "gw-key", silent: true}
	if got, _ := tc.next(t, tc.component(t), "own", "", ""); got != "gw-key" {
		t.Fatalf("the next message goes to %q, want gw-key", got)
	}
}

// Nothing waits or scans again for a launcher that was deleted, with substitutes or without.
func TestRemovedLauncherIsNotWaitedFor(t *testing.T) {
	shortenM7(t, &launcherRecoverySecond, time.Minute) // a wait would outlast the test
	for _, substitutes := range [][]string{nil, {"gw-key"}} {
		tc := afterRemoval{profile: "key", def: "gw-key", substitutes: substitutes}
		c := tc.component(t)
		c.ZshrcLaunchers(t.Context(), true)
		f := c.host.(segmentHost).serviceHost
		f.mu.Lock()
		f.launcherList = nil // a scan would fail
		f.mu.Unlock()
		start := time.Now()
		if got, _ := tc.next(t, c, "own", "", ""); got != "gw-key" || time.Since(start) > 30*time.Second {
			t.Errorf("substitutes %v: on %q after %v, want gw-key at once", substitutes, got, time.Since(start))
		}
	}
}

type sideHost struct {
	resetHost
	task bool
}

func (h sideHost) TaskViews(ctx context.Context) []assistantwire.TaskView {
	tasks := h.resetHost.TaskViews(ctx)
	if h.task {
		tasks = append(tasks, assistantwire.TaskView{ID: "report", RunMachineID: "server", RunSessionID: "side"})
	}
	return tasks
}

func (sideHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

// sideFixture is one conversation that never switched, "side", on the deleted "own" with a model and effort of its own.
func (tc afterRemoval) sideFixture(t *testing.T) *Component {
	t.Helper()
	c := tc.component(t)
	f := c.host.(segmentHost).serviceHost
	f.setSessions("server", proto.Session{SessionID: "side", Assistant: true, Agent: "claude", Launcher: "own", Model: "m-old", Effort: "max"})
	sh := sideHost{resetHost{profileHost{f}}, tc.task}
	c.host = sh
	c.logicalHistoryFn = func() LogicalHistoryCollaborator { return sh }
	c.scheduleFn = func() ScheduleCollaborator { return sh }
	return c
}

// A conversation that never switched goes on with the default as one that did: on the default's model and effort, not on
// what it ran before. What the message itself asks for stays. A visitor's stays refused, as every change of its launcher.
func TestUnswitchedConversationAfterRemoval(t *testing.T) {
	tc := afterRemoval{profile: "key", def: "gw-key", defModel: "m-default"}
	for name, one := range map[string]struct {
		asked         map[string]any
		visitor       bool
		model, effort any
	}{
		"nothing asked": {model: "m-default"},
		"an effort":     {asked: map[string]any{"effort": "low"}, model: "m-default", effort: "low"},
		"a model":       {asked: map[string]any{"model": "m-asked"}, model: "m-asked"},
		"a visitor's":   {visitor: true},
	} {
		c := tc.sideFixture(t)
		if one.visitor {
			c.policy = stubConversationPolicyPort{isVisitor: func(context.Context, string, string) bool { return true }}
		}
		p := map[string]any{"text": "continue", "launcher": "own", "model": "m-old", "effort": "max"}
		maps.Copy(p, one.asked)
		err := c.FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", p, true, false)
		if one.visitor {
			if err == nil {
				t.Errorf("%s: sent with %v, want a refusal", name, p)
			}
			continue
		}
		if err != nil || p["launcher"] != "gw-key" || p["model"] != one.model || p["effort"] != one.effort {
			t.Errorf("%s: sent with %v (%v), want gw-key, model %v, effort %v", name, p, err, one.model, one.effort)
		}
	}
}

// The default itself may be what was deleted, with its channel. A conversation that follows it goes to the substitutes
// configured for it, out of a key's private profile too; one that picked it does not leave that.
func TestDeletedDefaultGivesWayToItsSubstitute(t *testing.T) {
	for picked, want := range map[bool]string{false: "shell", true: ""} {
		tc := afterRemoval{profile: "key", def: "own", substitutes: []string{"shell"}}
		p := map[string]any{"text": "continue", "launcher": "own"}
		err := tc.sideFixture(t).FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", p, picked, false)
		if want != "" && (err != nil || p["launcher"] != want) || want == "" && err == nil {
			t.Errorf("picked %v: on %v (%v), want %q", picked, p["launcher"], err, want)
		}
	}
}

// A follow-up that keeps its task's model comes on the launcher the conversation ran. It goes where the task's other
// messages go all the same: to the default, before any substitute, also to one that is hidden from the pickers.
func TestTaskFollowupAfterRemoval(t *testing.T) {
	for _, tc := range []struct {
		def         string
		substitutes []string
		want, other string // and one in a conversation that is no task's
	}{
		{def: "shell", want: "shell"},
		{def: "shell", substitutes: []string{"gw-key"}, want: "shell", other: "gw-key"},
		{def: "cx", substitutes: []string{"shell"}, want: "shell"}, // the default is of another agent
	} {
		for task, want := range map[bool]string{true: tc.want, false: tc.other} {
			c := afterRemoval{profile: "key", def: tc.def, substitutes: tc.substitutes, task: task}.sideFixture(t)
			if err := c.PutSetting(t.Context(), LaunchersHiddenKey, []string{tc.def}); err != nil {
				t.Fatal(err)
			}
			p := map[string]any{"text": "continue", "launcher": "own", "model": "m-old", "effort": "max"}
			err := c.FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", p, true, false)
			if want != "" && (err != nil || p["launcher"] != want) || want == "" && err == nil {
				t.Errorf("task %v, default %s, substitutes %v: on %v (%v), want %q", task, tc.def, tc.substitutes, p["launcher"], err, want)
			}
		}
	}
}

// A message that names a model runs on the default as it is set, not on what stands in for it. When that was deleted, a
// conversation that follows it goes to the default's backup all the same, before any substitute, with the model asked for:
// whatever it ran last, the backup and that model included. The note names the default.
func TestDeletedDefaultWithAModelAskedGoesToItsBackup(t *testing.T) {
	for _, substitutes := range [][]string{nil, {"shell"}} {
		for _, ran := range []proto.Session{{Launcher: "own", Model: "m-old"}, {Launcher: "own", Model: "m-asked"}, {Launcher: "gw-key", Model: "m-old"}, {Launcher: "gw-key", Model: "m-asked"}, {Launcher: "claude"}} {
			for picked, want := range map[bool]string{false: "gw-key", true: strings.Join(substitutes, "")} {
				if picked && ran.Launcher == "gw-key" {
					want = "" // the substitute would take it out of the private profile it runs in now
				}
				c := afterRemoval{def: "own", backup: "gw-key", substitutes: substitutes}.sideFixture(t)
				ran.SessionID, ran.Assistant, ran.Agent = "side", true, "claude"
				c.host.(sideHost).serviceHost.setSessions("server", ran)
				ctx, note := WithLauncherNote(t.Context())
				p := map[string]any{"text": "continue", "launcher": "own", "model": "m-asked"}
				err := c.FinishAndCheckSendModel(ctx, "server", "side", "assistant", p, picked, true)
				if want != "" && (err != nil || p["launcher"] != want || p["launcher"] == "gw-key" && p["model"] != "m-asked") || want == "" && err == nil {
					t.Errorf("last on %s with %q, picked %v, substitutes %v: on %v with %v (%v), want %q", ran.Launcher, ran.Model, picked, substitutes, p["launcher"], p["model"], err, want)
				}
				if swapped := i18n.T(c.host.Lang(ctx), "assistant-start.launcher_swapped", i18n.Args{"launcher": "own", "machine": "server", "to": "gw-key"}); want == "gw-key" && *note != swapped {
					t.Errorf("last on %s, substitutes %v: the note says %q, want %q", ran.Launcher, substitutes, *note, swapped)
				}
			}
		}
	}
}

// Without a backup for the deleted default the refusal says that nothing replaces it, not that the default itself would
// take the conversation out of its private profile.
func TestDeletedDefaultWithoutABackupIsRefusedForItself(t *testing.T) {
	for _, on := range []string{"own", "gw-key", "claude"} {
		c := afterRemoval{def: "own"}.sideFixture(t)
		c.host.(sideHost).serviceHost.setSessions("server", proto.Session{SessionID: "side", Assistant: true, Agent: "claude", Launcher: on})
		err := c.FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", map[string]any{"launcher": "own", "model": "m-asked"}, false, true)
		var refusal *i18n.Message
		if !errors.As(err, &refusal) || refusal.Key != "assistant-start.launcher_no_substitute" {
			t.Errorf("last on %s: %v, want launcher_no_substitute", on, err)
		}
	}
}

// Refused, it is told where a change helps: in Model configuration when it follows the default, else in its own panel.
func TestRefusalAfterRemovalSaysWhereToChoose(t *testing.T) {
	for task, key := range map[bool]string{true: "assistant-start.launcher_no_substitute", false: "assistant-start.launcher_no_substitute_own"} {
		tc := afterRemoval{profile: "key", def: "cx", model: "m", task: task} // the default is of another agent
		_, _, switched := tc.component(t).ApplyLogicalSegmentDefault(t.Context(), "assistant", "server", "chat", "server",
			"own", "claude", "claude", "own", tc.model, "", "", "", "", false, false, map[string]any{}, afterRemovalEngine)
		unswitched := tc.sideFixture(t).FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", map[string]any{"launcher": "own"}, true, false)
		for way, err := range map[string]error{"switched": switched, "never switched": unswitched} {
			var refusal *i18n.Message
			if !errors.As(err, &refusal) || refusal.Key != key {
				t.Errorf("task %v, %s: %v, want %s", task, way, err, key)
			}
		}
	}
}

// A pick by hand may leave a deleted gateway's private profile, but for a sign-in in it: the computer would refuse every
// message, so the pick asks for a switch, as it does while the gateway is there.
func TestPickOutOfADeletedGatewaysProfile(t *testing.T) {
	for profile, refused := range map[string]bool{"key": false, "login": true, "": false} {
		c := afterRemoval{profile: profile, def: "claude"}.sideFixture(t)
		err := c.privateProfilePickRefusal(t.Context(), "server", "side", proto.ModelPick{Launcher: "shell"})
		if (err != nil) != refused || refused && !conversationhistory.IsLogicalRefusal(err, "explicit_switch_required") {
			t.Errorf("profile %q: %v, want refused %v", profile, err, refused)
		}
	}
}

// A report that comes while the managed launchers change leaves the records to the next one.
func TestForgettingWaitsForTheNextReport(t *testing.T) {
	c, _, _ := removedFixture(t)
	deleteManaged(t, c, "gw-key")
	report := map[string][]proto.Launcher{"server": {{Name: "gw-key", Source: "zshrc"}}}
	c.models.Mu.Lock()
	c.forgetRemoved(t.Context(), report)
	c.models.Mu.Unlock()
	if !isRemoved(t, c, "gw-key") {
		t.Fatal("dropped while the managed launchers change")
	}
	if c.forgetRemoved(t.Context(), report); isRemoved(t, c, "gw-key") {
		t.Fatal("the next report does not drop it")
	}
}
