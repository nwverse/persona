package models

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", BaseURL: "https://codex.example", APIKey: "example-key"}})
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
	for name, profile := range map[string]string{"gw-key": "key", "gw-login": "login", "cx": ""} {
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
	model       string // the segment's
	def, backup string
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
	record := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + tc.def}}
	if tc.backup != "" {
		record.Fallbacks = &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher." + tc.backup}}
	}
	for key, v := range map[string]any{ModelRecordKey("assistant"): record, LaunchersManagedKey: []StoredLauncher{gateway("own", "example-key"), gateway("gw-key", "example-key"), gateway("gw-login", "")}} {
		if err := st.PutSetting(t.Context(), key, v); err != nil {
			t.Fatal(err)
		}
	}
	c := newServiceOn(t, f, st)
	c.host = segmentHost{resetHost: resetHost{profileHost{f}}}
	if tc.limited {
		for i, reply := range []string{"reply-1", "reply-2"} { // one alone does not count
			c.PurposeHealthState().RecordObservedFailure(PurposeHealthKey{Purpose: "assistant", Provider: "launcher." + tc.def},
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

// next is the launcher the next message goes to while the segment runs launcher with model, "" when it is refused.
func (tc afterRemoval) next(t *testing.T, c *Component, launcher, model string) string {
	t.Helper()
	p := map[string]any{"text": "continue"}
	_, _, err := c.ApplyLogicalSegmentDefault(t.Context(), "assistant", "server", "chat", "server",
		launcher, "claude", "claude", launcher, model, "", "", "", "", false, tc.follows, p, afterRemovalEngine)
	if err != nil {
		return ""
	}
	to, _ := p["launcher"].(string)
	return to
}

// want is where the next message goes, by the rule alone.
func (tc afterRemoval) want() string {
	listed := func(n string) bool { return n != "away" && !(tc.silent && (n == "shell" || n == "cx")) }
	goesOn := func(n string) bool {
		return n != "" && n != "cx" && listed(n) && (tc.profile == "" || tc.profile != "login" && tc.follows || tc.profile == "key" && n == "gw-key")
	}
	if tc.follows {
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
			model:       rapid.SampledFrom([]string{"", "m"}).Draw(rt, "model"),
			def:         rapid.SampledFrom([]string{"claude", "shell", "cx", "gw-key", "gw-login", "away"}).Draw(rt, "default"),
			backup:      rapid.SampledFrom([]string{"", "shell", "cx", "gw-key"}).Draw(rt, "backup"),
			limited:     rapid.Bool().Draw(rt, "limited"),
			substitutes: rapid.SampledFrom([][]string{nil, {"shell"}, {"cx", "gw-key"}, {"gw-login", "gw-key"}}).Draw(rt, "substitutes"),
		}
		if tc.def == tc.backup {
			tc.backup = ""
		}
		c := tc.component(t)
		later := tc.next(t, c, "own", tc.model)
		moved := c.ResetLogicalPick(withRemovedLauncherPrune(t.Context()), "assistant", tc.follows, "server", "server", "own", "claude", "claude", "own", afterRemovalEngine).Launcher
		model := tc.model
		if moved != "own" || tc.follows {
			model = "" // the move clears it
		}
		atOnce := tc.next(t, c, moved, model)
		if tc.limited && strings.HasPrefix(tc.def, "gw-") && moved == tc.def && atOnce == tc.def && later == tc.backup {
			atOnce = later // once moved into a gateway's private profile, it does not leave that for the backup
		}
		if atOnce != later || later != tc.want() {
			rt.Fatalf("%+v: moved to %s, then on %q; asked later, on %q; want %q", tc, moved, atOnce, later, tc.want())
		}
	})
}

// A computer that lists no launchers of its own can't say that one is missing. The record does.
func TestRemovedLauncherWithoutAComputersList(t *testing.T) {
	tc := afterRemoval{profile: "key", follows: true, def: "gw-key", silent: true}
	if got := tc.next(t, tc.component(t), "own", ""); got != "gw-key" {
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
		if got := tc.next(t, c, "own", ""); got != "gw-key" || time.Since(start) > 30*time.Second {
			t.Errorf("substitutes %v: on %q after %v, want gw-key at once", substitutes, got, time.Since(start))
		}
	}
}

type visitorPolicy struct{ stubConversationPolicyPort }

func (visitorPolicy) IsVisitorConversation(context.Context, string, string) bool { return true }

// A conversation that never switched goes on with the default as one that did; a visitor's stays refused, as every change
// of its launcher is.
func TestUnswitchedConversationAfterRemoval(t *testing.T) {
	for visitor, want := range map[bool]string{false: "gw-key", true: ""} {
		tc := afterRemoval{profile: "key", def: "gw-key"}
		c := tc.component(t)
		f := c.host.(segmentHost).serviceHost
		f.setSessions("server", proto.Session{SessionID: "side", Assistant: true, Agent: "claude", Launcher: "own"})
		c.host = profileHost{f}
		if visitor {
			c.policy = visitorPolicy{}
		}
		p := map[string]any{"text": "continue", "launcher": "own"}
		err := c.FinishAndCheckSendModel(t.Context(), "server", "side", "assistant", p, true, false)
		if got := p["launcher"]; want != "" && (err != nil || got != want) || want == "" && err == nil {
			t.Errorf("visitor %v: on %v (%v), want %q", visitor, got, err, want)
		}
	}
}
