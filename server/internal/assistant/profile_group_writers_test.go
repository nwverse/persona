//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// Represent the two non-settings tables as distinct keys in the test store's atomic batch.
// Only the store is simulated: the profile writer has to choose the right transaction and revision.
const testDigestRow, testBindingsRow = "test.attention_digest", "test.outside_bindings"

type profileGroupStore struct {
	*groupInterleavingStore
	afterGroupRead func()
}

func (st *profileGroupStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	rev, ok, err := st.casTestStore.SettingWithRevision(ctx, key, out)
	if key == conversationTagsKey && ctx.Value(groupRequestKey{}) != nil && ok && err == nil && st.afterGroupRead != nil {
		// The move has taken its snapshot, but has not acquired the Service's commit locks.
		fn := st.afterGroupRead
		st.afterGroupRead = nil
		fn()
	}
	return rev, ok, err
}

func withSideRow(values map[string]any, key string, row any) map[string]any {
	batch := make(map[string]any, len(values)+1)
	maps.Copy(batch, values)
	batch[key] = row
	return batch
}

func (st *profileGroupStore) SettingsWithAttentionDigestRevision(ctx context.Context, key string, out any) (int64, *int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, err := st.memStore.Setting(ctx, key, out); err != nil {
		return 0, nil, err
	}
	var minutes *int
	_, err := st.memStore.Setting(ctx, testDigestRow, &minutes)
	return st.revs[key], minutes, err
}

func (st *profileGroupStore) SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error) {
	_, digest, err := st.SettingsWithAttentionDigestRevision(ctx, key, out)
	return digest, err
}

func (st *profileGroupStore) PutAttentionDigest(ctx context.Context, minutes int) error {
	return st.PutSetting(ctx, testDigestRow, minutes)
}

func (st *profileGroupStore) PutSettingsWithAttentionDigest(ctx context.Context, values map[string]any, minutes int) error {
	return st.PutSettings(ctx, withSideRow(values, testDigestRow, minutes))
}

func (st *profileGroupStore) CompareSettingsWithAttentionDigest(ctx context.Context, expected map[string]int64, values map[string]any, minutes int) (bool, error) {
	_, saved, err := st.CompareSettingsRevisions(ctx, expected, withSideRow(values, testDigestRow, minutes))
	return saved, err
}

func (st *profileGroupStore) OutsideDirections(ctx context.Context) (map[string]db.OutsideDirection, error) {
	refs := map[string]db.OutsideDirection{}
	_, err := st.Setting(ctx, testBindingsRow, &refs)
	return refs, err
}

func (st *profileGroupStore) CreateOutsideDirectionWithRevision(ctx context.Context, id string, ref db.OutsideDirection, rev int64, values map[string]any) error {
	refs, err := st.OutsideDirections(ctx)
	if err != nil {
		return err
	}
	refs[id] = ref
	_, saved, err := st.CompareSettingsRevisions(ctx, map[string]int64{settingsKey: rev}, withSideRow(values, testBindingsRow, refs))
	if err == nil && !saved {
		return db.ErrSettingRevisionConflict
	}
	return err
}

const profileGroupMove = "conversations/side/group"

func newProfileGroupStore(t *testing.T) *profileGroupStore {
	t.Helper()
	st := &profileGroupStore{groupInterleavingStore: &groupInterleavingStore{casTestStore: newCASTestStore()}}
	if err := st.PutSettings(t.Context(), map[string]any{
		settingsKey:         Settings{MachineID: "server", Main: "conv1", ConversationGroups: []assistantwire.ConversationGroup{{Tag: "planning", Color: "blue"}}, TodosV2DigestWindowMinutes: new(30)},
		conversationTagsKey: map[string]*conversationTags{"side": {MachineID: "server", Tags: []string{"planning"}, By: titleByUser}},
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func requireProfileGroupMove(t *testing.T, st *profileGroupStore) {
	t.Helper()
	v, tags := conversationGroupRows(t, st)
	if len(v.ConversationGroups) != 2 || v.ConversationGroups[0].Tag != "planning" || v.ConversationGroups[1].Tag != "trip" || tags["side"] == nil || !slices.Equal(tags["side"].Tags, []string{"trip"}) {
		t.Fatalf("move did not persist both the group and its member: groups=%v, side=%+v", v.ConversationGroups, tags["side"])
	}
}

// A second Service moves the conversation and creates a group after the losing writer has chosen its batch.
// Observe the losing manager's last-good cache directly, without refilling it from the winning rows.
func interleaveProfileGroupMove(t *testing.T, st *profileGroupStore, loser *Service, writeKeys ...string) func() {
	t.Helper()
	f := newFakeHub().withMachine()
	winner := newServiceOnOpts(t, f, st.casTestStore, Options{Hub: groupObservingHub{f}})
	// Leader reconciliation runs on its own clock and is not part of this group commit.
	winner.directions.after = newFakeClock().After
	if _, ok := loser.savedSettings(t.Context()); !ok {
		t.Fatal("could not prime profile")
	}
	if _, ok := loser.conversationTagsRecords(); !ok {
		t.Fatal("could not prime tags")
	}
	cache := groupCache(t, loser)
	rev := groupRow(t, st.casTestStore, settingsKey).revision
	var profile, book groupStoredRow
	st.beforeCAS = func() {
		groupRequest(t, winner, http.MethodPut, profileGroupMove, moveToTrip, http.StatusOK, true)
		requireProfileGroupMove(t, st)
		profile, book = groupRow(t, st.casTestStore, settingsKey), groupRow(t, st.casTestStore, conversationTagsKey)
	}
	return func() {
		t.Helper()
		slices.Sort(writeKeys)
		if st.calls != 1 || !maps.Equal(st.expected, map[string]int64{settingsKey: rev}) || !slices.Equal(st.valueKeys, writeKeys) {
			t.Fatalf("want one transaction guarding revision %d for %v; got %d, expected %v, writes %v", rev, writeKeys, st.calls, st.expected, st.valueKeys)
		}
		if !reflect.DeepEqual(profile, groupRow(t, st.casTestStore, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, st.casTestStore, conversationTagsKey)) {
			t.Fatal("stale writer changed the winning profile or tag book")
		}
		if !reflect.DeepEqual(cache, groupCache(t, loser)) {
			t.Fatal("rejected write changed the losing manager's profile, digest, tag cache or generation")
		}
	}
}

func TestProfileGroupWritersAttentionAndRetention(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		writes     []string
	}{
		{"profile and digest", `{"notes":"losing edit","todos_v2_digest_window_minutes":120}`, []string{settingsKey, testDigestRow}},
		{"retention", `{"notes":"losing edit","workspace_cleanup_retention":"off"}`, []string{settingsKey, taskworkspace.RetentionSettingKey}},
		{"retention and digest", `{"notes":"losing edit","workspace_cleanup_retention":"off","todos_v2_digest_window_minutes":120}`, []string{settingsKey, taskworkspace.RetentionSettingKey, testDigestRow}},
		{"standalone digest", "", []string{testDigestRow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == "" && !taskWorkspaceCompiled() {
				t.Skip("the standalone route needs the task-workspace module")
			}
			st := newProfileGroupStore(t)
			if err := st.PutSettings(t.Context(), map[string]any{
				taskworkspace.RetentionSettingKey: taskworkspace.RetentionSetting{Override: "24h", Since: time.Unix(100, 0).UTC()},
				testDigestRow:                     60,
				modulesKey:                        ModuleSwitch{Enabled: []string{taskWorkspaceID}},
			}); err != nil {
				t.Fatal(err)
			}
			f := newFakeHub().withMachine()
			loser := newServiceOnOpts(t, f, st, Options{Hub: groupObservingHub{f}, ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf)})
			retention, digest := groupRow(t, st.casTestStore, taskworkspace.RetentionSettingKey), groupRow(t, st.casTestStore, testDigestRow)
			check := interleaveProfileGroupMove(t, st, loser, tc.writes...)
			if tc.body != "" {
				ordinaryGroupRefusal(t, loser, http.MethodPatch, "/api/v1/assistant", tc.body)
			} else {
				ordinaryGroupRefusal(t, loser, http.MethodPut, taskWorkspacePrefix+"/attention-prefs?manager=assistant", `{"digest_window_minutes":120}`)
			}
			check()
			if !reflect.DeepEqual(retention, groupRow(t, st.casTestStore, taskworkspace.RetentionSettingKey)) || !reflect.DeepEqual(digest, groupRow(t, st.casTestStore, testDigestRow)) {
				t.Fatal("rejected profile edit changed retention or the authoritative digest row")
			}
		})
	}
}

// A settings_changed event names the manager, not the digest. Read what a client would see when the move broadcasts.
type profileGroupDigestHub struct {
	groupObservingHub
	onSettings func(context.Context)
}

func (h profileGroupDigestHub) Broadcast(ctx context.Context, b Broadcast) {
	if ctx.Value(groupRequestKey{}) != nil {
		var event assistantwire.SettingsChangedEvent
		if json.Unmarshal(b.Message, &event) == nil && event.Type == assistantwire.SettingsChangedEventType {
			h.onSettings(ctx)
		}
	}
	h.groupObservingHub.Broadcast(ctx, b)
}

func TestProfileGroupWritersMovePreservesDigest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		localSave bool
	}{
		{"same Service saves after move reads", true},
		{"local cache older than move reads", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newProfileGroupStore(t)
			mustDo(t, st.PutAttentionDigest(ctx, 60))
			f := newFakeHub().withMachine()
			var s *Service
			hub := profileGroupDigestHub{groupObservingHub{f}, func(ctx context.Context) {
				got, err := (workspaceConfigPort{s}).AttentionPrefs(ctx)
				if err != nil || got.DigestWindowMinutes != 120 {
					t.Errorf("at the move's settings_changed: digest = %d, err = %v; want 120", got.DigestWindowMinutes, err)
				}
			}}
			s = newServiceOnOpts(t, f, st, Options{Hub: hub})
			s.directions.after = newFakeClock().After
			port := workspaceConfigPort{s}
			if got, err := port.AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 60 {
				t.Fatalf("initial digest = %d, err = %v; want 60", got.DigestWindowMinutes, err)
			}
			profile, book := groupRow(t, st.casTestStore, settingsKey), groupRow(t, st.casTestStore, conversationTagsKey)
			digest := groupRow(t, st.casTestStore, testDigestRow)
			if !tc.localSave {
				// The store is already ahead of the cache before the move begins. Do not prefer that cached 60 either.
				mustDo(t, st.PutAttentionDigest(ctx, 120))
			}
			st.afterGroupRead = func() {
				if cached := groupCache(t, s).digest; st.calls != 0 || cached == nil || *cached != 60 {
					t.Fatal("expected the move to have read its rows but not committed or refreshed the local cache")
				}
				if tc.localSave {
					if got, err := port.SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
						t.Fatalf("interleaved digest save = %d, err = %v; want 120", got.DigestWindowMinutes, err)
					}
				}
				if !reflect.DeepEqual(profile, groupRow(t, st.casTestStore, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, st.casTestStore, conversationTagsKey)) {
					t.Fatal("saving only the digest changed the assistant or tag row/revision")
				}
			}
			groupRequest(t, s, http.MethodPut, profileGroupMove, moveToTrip, http.StatusOK, true)
			if st.afterGroupRead != nil || st.calls != 1 {
				t.Fatal("expected the captured move to commit once after the digest save")
			}
			requireProfileGroupMove(t, st)
			if groupRow(t, st.casTestStore, settingsKey).revision != profile.revision+1 || groupRow(t, st.casTestStore, conversationTagsKey).revision != book.revision+1 {
				t.Fatal("the move did not advance both its row revisions once")
			}
			if got := groupRow(t, st.casTestStore, testDigestRow); string(got.value) != "120" || got.revision != digest.revision+1 {
				t.Fatalf("digest row = %s @ %d; want only the standalone save of 120 @ %d", got.value, got.revision, digest.revision+1)
			}
			if cached := groupCache(t, s).digest; cached == nil || *cached != 120 {
				t.Error("the move did not keep the latest digest in the local profile cache")
			}
		})
	}
}

func TestProfileGroupWritersStandaloneDigest(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "revision store"
		if legacy {
			name = "legacy store"
		}
		t.Run(name, func(t *testing.T) {
			st := newProfileGroupStore(t)
			var store Store = st
			if legacy {
				store = struct {
					Store
					attentionPreferenceStore
				}{st, st}
			}
			s := newServiceOn(t, newFakeHub().withMachine(), store)
			ctx := t.Context()
			// Before the first workspace save an older client edits only the legacy JSON field.
			if _, err := s.updateAttentionDigest(ctx, 60, false, new(30)); err != nil {
				t.Fatal(err)
			}
			var profile Settings
			digest, err := st.SettingsWithAttentionDigest(ctx, settingsKey, &profile)
			if err != nil || digest != nil || profile.todosV2DigestWindowMinutes() != 60 {
				t.Fatalf("legacy value = %d, override = %v, err = %v", profile.todosV2DigestWindowMinutes(), digest, err)
			}
			before := groupRow(t, st.casTestStore, settingsKey)
			if got, err := (workspaceConfigPort{s}).SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
				t.Fatalf("first workspace digest = %v, %v", got, err)
			}
			if _, err := s.updateAttentionDigest(ctx, 0, false, new(120)); err != nil {
				t.Fatal(err)
			}
			digest, err = st.SettingsWithAttentionDigest(ctx, settingsKey, &profile)
			if err != nil || digest == nil || *digest != 0 || !reflect.DeepEqual(before, groupRow(t, st.casTestStore, settingsKey)) {
				t.Fatal("standalone digest updates must not rewrite the JSON profile or bump its revision")
			}
		})
	}
}

func TestProfileGroupWritersOutsideBinding(t *testing.T) {
	st := newProfileGroupStore(t)
	ctx := t.Context()
	old := db.OutsideDirection{MachineID: "server", SessionID: "old-agent"}
	if err := st.PutSettings(ctx, map[string]any{directionsKey: map[string]*direction{"old": {Name: "Old", By: directionByUser}}, testBindingsRow: map[string]db.OutsideDirection{"old": old}}); err != nil {
		t.Fatal(err)
	}
	f := newFakeHub().withMachine()
	f.hello.KB = &KBSettings{}
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "agent"})
	loser := newServiceOnOpts(t, f, st, Options{Hub: groupObservingHub{f}, KB: &knowledge.Options{Dir: t.TempDir()}})
	t.Cleanup(loser.knowledge.End)
	if _, err := kbEng(t, loser).Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"}); err != nil {
		t.Fatal(err)
	}
	if d := loser.directionOf("old"); d == nil || d.Outside == nil {
		t.Fatal("could not prime direction and binding cache")
	}
	directions, bindings := groupRow(t, st.casTestStore, directionsKey), groupRow(t, st.casTestStore, testBindingsRow)
	check := interleaveProfileGroupMove(t, st, loser, settingsKey, directionsKey, testBindingsRow)
	ordinaryGroupRefusal(t, loser, http.MethodPost, "/api/v1/assistant/directions", `{"name":"New","project":"release","machine_id":"server","session_id":"agent"}`)
	check()
	if !reflect.DeepEqual(directions, groupRow(t, st.casTestStore, directionsKey)) || !reflect.DeepEqual(bindings, groupRow(t, st.casTestStore, testBindingsRow)) {
		t.Fatal("failed create changed the directions row or left an outside binding")
	}
	loser.directions.mu.Lock()
	defer loser.directions.mu.Unlock()
	if len(loser.directions.m) != 1 || loser.directions.m["old"].Outside.SessionID != old.SessionID {
		t.Fatal("failed create installed the proposed direction in memory")
	}
}

func TestProfileGroupWritersArchive(t *testing.T) {
	for _, name := range []string{"ordinary", "active direction"} {
		t.Run(name, func(t *testing.T) {
			st := newProfileGroupStore(t)
			ctx := t.Context()
			profile, _ := conversationGroupRows(t, st)
			writes := []string{archivedKey}
			if name == "active direction" {
				profile.Leaders = []string{"side"}
				writes = append(writes, settingsKey)
			}
			if err := st.PutSettings(ctx, map[string]any{settingsKey: profile, archivedKey: map[string]*convArchived{"old": {MachineID: "server"}}, directionsKey: map[string]*direction{"side": {MachineID: "server"}}, supervisionRolesKey: map[string]string{supervisionRoleKey("server", "side"): "leader"}}); err != nil {
				t.Fatal(err)
			}
			f := newFakeHub().withMachine()
			loser := newServiceOnOpts(t, f, st, Options{Hub: groupObservingHub{f}})
			archives, dirs, roles := groupRow(t, st.casTestStore, archivedKey), groupRow(t, st.casTestStore, directionsKey), groupRow(t, st.casTestStore, supervisionRolesKey)
			if !loser.isArchived("old") || loser.directionOf("side") == nil {
				t.Fatal("could not prime archive and direction caches")
			}
			check := interleaveProfileGroupMove(t, st, loser, writes...)
			ordinaryGroupRefusal(t, loser, http.MethodPost, "/api/v1/assistant/conversations/side/archive", "")
			check()
			if !reflect.DeepEqual(archives, groupRow(t, st.casTestStore, archivedKey)) || !reflect.DeepEqual(dirs, groupRow(t, st.casTestStore, directionsKey)) || !reflect.DeepEqual(roles, groupRow(t, st.casTestStore, supervisionRolesKey)) || loser.isArchived("side") || loser.directionOf("side").RoleInEffect != "" {
				t.Fatal("rejected archive changed the archive, direction or supervision role")
			}
		})
	}
}

func TestProfileGroupWritersIdleRotation(t *testing.T) {
	st := newProfileGroupStore(t)
	f := newFakeHub().withMachine()
	loser := newServiceOn(t, f, st)
	now := time.Now().UTC().Truncate(time.Second)
	row := idleRotationFixture(t, loser, f, now)
	row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
	f.setSessions("server", row)
	if err := st.PutSettings(t.Context(), map[string]any{archivedKey: map[string]*convArchived{"older": {MachineID: "server"}}, mainHandoffKey: mainHandoff{From: "older", Summary: "Previous summary"}}); err != nil {
		t.Fatal(err)
	}
	archived, handoff := groupRow(t, st.casTestStore, archivedKey), groupRow(t, st.casTestStore, mainHandoffKey)
	check := interleaveProfileGroupMove(t, st, loser, settingsKey, archivedKey, mainHandoffKey)
	ctx := context.WithValue(t.Context(), groupRequestKey{}, &groupNotifications{})
	if old, err := loser.rotateMainIfIdle(ctx, now, &mainRotationHistory{}); old != "" || !errors.Is(err, errProfileConflict) {
		t.Fatalf("rotation returned %q, %v; want no cutover and a profile conflict", old, err)
	}
	check()
	if !reflect.DeepEqual(archived, groupRow(t, st.casTestStore, archivedKey)) || !reflect.DeepEqual(handoff, groupRow(t, st.casTestStore, mainHandoffKey)) || loser.isArchived(row.SessionID) || loser.loadHandoff(ctx).From != "older" {
		t.Fatal("rejected idle rotation archived the active main or replaced the previous handoff")
	}
}
