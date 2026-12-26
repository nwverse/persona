package models

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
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
	if _, there := c.ManagedNamed(t.Context(), "gw-key"); err == nil || !there || len(c.removedLaunchers(t.Context())) != 0 {
		t.Fatalf("after a failed deletion (%v): still managed %v, recorded %v", err, there, c.removedLaunchers(t.Context()))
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
	list := c.recordRemoved(ctx, nil, names)
	if len(list) != maxRemovedLaunchers || list[0].Name != "gone-1" || list[len(list)-1].Name != names[len(names)-1] {
		t.Fatalf("kept %d from %s to %s, want the newest %d", len(list), list[0].Name, list[len(list)-1].Name, maxRemovedLaunchers)
	}
	day := 24 * time.Hour
	if err := c.PutSetting(ctx, LaunchersRemovedKey, []removedLauncher{{Name: "old", At: time.Now().Add(-366 * day)}, {Name: "recent", At: time.Now().Add(-364 * day)}}); err != nil {
		t.Fatal(err)
	}
	if isRemoved(t, c, "old") || !isRemoved(t, c, "recent") {
		t.Fatal("a record counts for a year")
	}
	if list := c.recordRemoved(ctx, nil, []string{"recent"}); len(list) != 1 || time.Since(list[0].At) > time.Minute {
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
		st.SetRaw(LaunchersRemovedKey, []byte(raw))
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
	st.FailKey(LaunchersRemovedKey, errors.New("unreadable now"))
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
