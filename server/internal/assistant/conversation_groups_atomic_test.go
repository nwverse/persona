//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	planningSnapshot = `[{"tag":"planning","color":"blue"}]`
	moveToTrip       = `{"group":"trip","expected_conversation_groups":` + planningSnapshot + `}`
	movePath         = "conversations/conv-b-0002/group"
)

// Notifications from seeding the fleet (in particular origins backfill) can arrive after a test request. Observe
// the request at the Hub boundary rather than subtracting global counts or waiting an arbitrary length of time.
type groupRequestKey struct{}
type groupNotifications struct {
	sync.Mutex
	managers  []assistantwire.ManagerID
	snapshots int
}
type groupObservingHub struct{ Hub }

func (h groupObservingHub) Broadcast(ctx context.Context, b Broadcast) {
	if n, ok := ctx.Value(groupRequestKey{}).(*groupNotifications); ok {
		var event assistantwire.SettingsChangedEvent
		if json.Unmarshal(b.Message, &event) == nil && event.Type == assistantwire.SettingsChangedEventType {
			n.Lock()
			n.managers = append(n.managers, event.Manager)
			n.Unlock()
		}
	}
	h.Hub.Broadcast(ctx, b)
}

func (h groupObservingHub) Snapshot(ctx context.Context, snap Snapshot) (SnapshotResult, error) {
	if n, ok := ctx.Value(groupRequestKey{}).(*groupNotifications); ok {
		n.Lock()
		n.snapshots++
		n.Unlock()
	}
	return h.Hub.Snapshot(ctx, snap)
}

func conversationGroupsAtomicFleet(t *testing.T, st Store, options ...func(*Options)) *fleetTest {
	t.Helper()
	options = append(options, func(o *Options) { o.Hub = groupObservingHub{o.Hub} })
	ft := seedTagsFleet(t, newFleetTestOn(t, st, options...))
	setSettings(t, ft.s, func(v *Settings) {
		v.ConversationGroups = []assistantwire.ConversationGroup{{Tag: "planning", Color: "blue"}}
		v.ConversationTagFilters = []string{"planning", "trip"}
	})
	for id, tags := range map[string][]string{"conv-a-0001": {"planning", "misc"}, "conv-b-0002": {"planning", "keep"}} {
		if _, err := ft.s.setConversationTags(t.Context(), "mac", id, tags, titleByUser); err != nil {
			t.Fatal(err)
		}
	}
	settleOriginsBackfill(t, ft.s)
	return ft
}

func observedGroupHTTP(t *testing.T, s *Service, method, path, body string) (*httptest.ResponseRecorder, *groupNotifications) {
	t.Helper()
	n := &groupNotifications{}
	ctx := context.WithValue(t.Context(), groupRequestKey{}, n)
	r := asApp(httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
	r.Header.Set(RoleHeader, roleFull)
	r.Header.Set(assistantwire.ManagerHeader, s.managerIdentity())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w, n
}

func groupRequest(t *testing.T, s *Service, method, path, body string, status int, changed bool) {
	t.Helper()
	w, n := observedGroupHTTP(t, s, method, "/api/v1/assistant/"+path, body)
	if w.Code != status {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if status == http.StatusOK {
		var answer assistantwire.ConversationGroupAnswer
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || !answer.OK || answer.Changed != changed {
			t.Fatalf("%s %s: expected ok and changed=%v; got %s", method, path, changed, w.Body)
		}
	}
	var managers []assistantwire.ManagerID
	if changed {
		managers = []assistantwire.ManagerID{assistantwire.ManagerID(s.managerIdentity())}
	}
	n.Lock()
	defer n.Unlock()
	if n.snapshots != len(managers) || !slices.Equal(n.managers, managers) {
		t.Fatalf("%s %s: request published %d snapshots and notified managers %v; want %d and %v", method, path, n.snapshots, n.managers, len(managers), managers)
	}
}

// All three real routes share the durable settings and tags rows. Renaming also affects records outside the visible
// conversation list, without changing their machine or the relative order of unrelated tags.
func TestConversationGroupsAtomicRoutesCommitSettingsAndTags(t *testing.T) {
	st := newCASTestStore()
	ft := conversationGroupsAtomicFleet(t, st)
	groupRequest(t, ft.s, http.MethodPut, "conversation-groups", `{"conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"trip","color":"pink"}],"expected_conversation_groups":`+planningSnapshot+`}`, http.StatusOK, true)
	groupRequest(t, ft.s, http.MethodPut, movePath, `{"group":"planning","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"trip","color":"pink"}]}`, http.StatusOK, false)
	groupRequest(t, ft.s, http.MethodPut, movePath, `{"group":"trip","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"trip","color":"pink"}]}`, http.StatusOK, true)
	groupRequest(t, ft.s, http.MethodPut, "conversations/conv-a-0001/group", `{"group":"trip","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"trip","color":"pink"}]}`, http.StatusOK, true)
	if _, err := ft.s.setArchived(t.Context(), "mac", "conv-b-0002", true, titleByUser); err != nil {
		t.Fatal(err)
	}
	groupRequest(t, ft.s, http.MethodPost, "conversation-groups/rename", `{"from":"trip","to":"travel","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"trip","color":"pink"}]}`, http.StatusOK, true)
	settings, tags := conversationGroupRows(t, st)
	groups := []assistantwire.ConversationGroup{{Tag: "planning", Color: "blue"}, {Tag: "travel", Color: "pink"}}
	if !slices.Equal(settings.ConversationGroups, groups) || !slices.Equal(settings.ConversationTagFilters, []string{"planning", "travel"}) {
		t.Fatalf("renamed groups %v, filters %v", settings.ConversationGroups, settings.ConversationTagFilters)
	}
	for id, ordinary := range map[string]string{"conv-a-0001": "misc", "conv-b-0002": "keep"} {
		if rec := tags[id]; rec == nil || !slices.Equal(rec.Tags, []string{ordinary, "travel"}) || rec.MachineID != "mac" || rec.By != titleByUser {
			t.Fatalf("renamed record %s: %+v", id, rec)
		}
	}
}

func conversationGroupRows(t *testing.T, st Store) (Settings, map[string]*conversationTags) {
	t.Helper()
	var settings Settings
	var tags map[string]*conversationTags
	for key, out := range map[string]any{settingsKey: &settings, conversationTagsKey: &tags} {
		if ok, err := st.Setting(t.Context(), key, out); err != nil || !ok {
			t.Fatalf("read %s: present=%v err=%v", key, ok, err)
		}
	}
	return settings, tags
}

type groupStoredRow struct {
	value    json.RawMessage
	revision int64
}

func groupRow(t *testing.T, st *casTestStore, key string) groupStoredRow {
	t.Helper()
	var row groupStoredRow
	rev, ok, err := st.SettingWithRevision(t.Context(), key, &row.value)
	if err != nil || !ok {
		t.Fatalf("read %s: present=%v err=%v", key, ok, err)
	}
	row.revision = rev
	return row
}

type groupCachedState struct {
	generation uint64
	at         time.Time
	digest     *int
	settings   []byte
	tags       []byte
	loaded     bool
}

func groupCache(t *testing.T, s *Service) groupCachedState {
	t.Helper()
	s.tags.mu.Lock()
	defer s.tags.mu.Unlock()
	s.prefs.mu.Lock()
	defer s.prefs.mu.Unlock()
	settings, err := json.Marshal(s.prefs.cached)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := json.Marshal(s.tags.m)
	if err != nil {
		t.Fatal(err)
	}
	var digest *int
	if cached := s.prefs.cached; cached != nil && cached.attentionDigest != nil {
		v := *cached.attentionDigest
		digest = &v
	}
	return groupCachedState{s.prefs.gen, s.prefs.at, digest, settings, tags, s.tags.loaded}
}

// The test hook is inside the real route's compare-and-set, not between two HTTP requests. The competing writer
// commits directly on the same store, independently of the losing manager's process locks and caches.
type groupInterleavingStore struct {
	*casTestStore
	beforeCAS func()
	calls     int
	expected  map[string]int64
	valueKeys []string
}

func (s *groupInterleavingStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if ctx.Value(groupRequestKey{}) != nil {
		s.calls++
		s.expected = maps.Clone(expected)
		s.valueKeys = slices.Sorted(maps.Keys(values))
		if s.beforeCAS != nil {
			s.beforeCAS()
		}
	}
	return s.casTestStore.CompareSettingsRevisions(ctx, expected, values)
}

func TestConversationGroupsAtomicMoveAndCreate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"success", http.StatusOK}, {"settings conflict", http.StatusConflict}, {"tag conflict", http.StatusConflict}, {"storage failure", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newCASTestStore()
			st := &groupInterleavingStore{casTestStore: base}
			ft := conversationGroupsAtomicFleet(t, st)
			profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
			before := groupCache(t, ft.s)
			wantProfile, wantBook := profile, book
			switch tc.name {
			case "settings conflict":
				st.beforeCAS = func() {
					settings, _ := conversationGroupRows(t, base)
					settings.ConversationGroups = append(settings.ConversationGroups, assistantwire.ConversationGroup{Tag: "elsewhere", Color: "amber"})
					if err := base.PutSetting(t.Context(), settingsKey, settings); err != nil {
						t.Fatal(err)
					}
					wantProfile = groupRow(t, base, settingsKey)
				}
			case "tag conflict":
				st.beforeCAS = func() {
					_, tags := conversationGroupRows(t, base)
					tags["conv-a-0001"].Tags = append(tags["conv-a-0001"].Tags, "other-device")
					if err := base.PutSetting(t.Context(), conversationTagsKey, tags); err != nil {
						t.Fatal(err)
					}
					wantBook = groupRow(t, base, conversationTagsKey)
				}
			case "storage failure":
				base.FailPuts(errors.New("test write failure"))
			}
			success := tc.status == http.StatusOK
			groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, tc.status, success)
			wantRevs := map[string]int64{settingsKey: profile.revision, conversationTagsKey: book.revision, deletedConversationsKey: 0}
			if st.calls != 1 || !maps.Equal(st.expected, wantRevs) || !slices.Equal(st.valueKeys, []string{settingsKey, conversationTagsKey}) {
				t.Fatalf("want one CAS of both captured revisions %v; got %d calls, expected=%v values=%v", wantRevs, st.calls, st.expected, st.valueKeys)
			}
			afterProfile, afterBook := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
			after := groupCache(t, ft.s)
			if !success {
				if !reflect.DeepEqual(afterProfile, wantProfile) || !reflect.DeepEqual(afterBook, wantBook) {
					t.Fatal("failed move changed a row or revision, or lost the competing write")
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("failed move changed a cached book or generation")
				}
				return
			}
			settings, tags := conversationGroupRows(t, base)
			groups := []assistantwire.ConversationGroup{{Tag: "planning", Color: "blue"}, {Tag: "trip", Color: "green"}}
			if !slices.Equal(settings.ConversationGroups, groups) || tags["conv-b-0002"] == nil || !slices.Equal(tags["conv-b-0002"].Tags, []string{"keep", "trip"}) || !slices.Equal(tags["conv-a-0001"].Tags, []string{"planning", "misc"}) {
				t.Fatalf("move-and-create: groups %v, tags %v", settings.ConversationGroups, tags)
			}
			if afterProfile.revision != profile.revision+1 || afterBook.revision != book.revision+1 || after.generation != before.generation+1 || !after.loaded || !bytes.Equal(afterProfile.value, after.settings) || !bytes.Equal(afterBook.value, after.tags) {
				t.Fatal("successful move did not install the committed pair in both caches exactly once")
			}
		})
	}
}

// A second manager can save the digest without changing either group row or the first manager's cache generation.
// Observe the effective value at the first settings notification, before later publication can refresh the cache.
func TestConversationGroupsAtomicMoveAfterRemoteDigest(t *testing.T) {
	for _, outage := range []bool{false, true} {
		name := "digest readable"
		if outage {
			name = "digest unavailable after commit"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := newProfileGroupStore(t)
			mustDo(t, st.PutAttentionDigest(ctx, 60))
			other := newServiceOn(t, newFakeHub().withMachine(), st)
			f := newFakeHub().withMachine()
			var s *Service
			h := profileGroupDigestHub{groupObservingHub{f}, func(ctx context.Context) {
				got, err := (workspaceConfigPort{s}).AttentionPrefs(ctx)
				if outage {
					if !errors.Is(err, errAssistantSettingsUnread) {
						t.Errorf("got digest %d, err %v during read failure; want unreadable, not a fresh value", got.DigestWindowMinutes, err)
					}
					st.FailSettings(nil)
				} else if err != nil || got.DigestWindowMinutes != 120 {
					t.Errorf("digest at group notification = %d, err %v; want remote value 120", got.DigestWindowMinutes, err)
				}
			}}
			s = newServiceOnOpts(t, f, st, Options{Hub: h})
			s.directions.after = newFakeClock().After
			if got, err := (workspaceConfigPort{s}).AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 60 {
				t.Fatalf("initial digest = %d, err %v", got.DigestWindowMinutes, err)
			}
			gen := groupCache(t, s).generation
			profile, book := groupRow(t, st.casTestStore, settingsKey), groupRow(t, st.casTestStore, conversationTagsKey)
			st.beforeCAS = func() {
				if _, err := (workspaceConfigPort{other}).SaveAttentionPrefs(ctx, 120); err != nil {
					t.Fatal(err)
				}
				if outage {
					st.FailSettings(errors.New("temporary read failure")) // writes still work
				}
			}
			defer st.FailSettings(nil)
			groupRequest(t, s, http.MethodPut, profileGroupMove, moveToTrip, http.StatusOK, true)
			requireProfileGroupMove(t, st)
			if groupRow(t, st.casTestStore, settingsKey).revision != profile.revision+1 || groupRow(t, st.casTestStore, conversationTagsKey).revision != book.revision+1 || groupCache(t, s).generation != gen+1 {
				t.Fatal("the committed move must advance both revisions and its local generation exactly once")
			}
			if got, err := (workspaceConfigPort{s}).AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 120 {
				t.Fatalf("digest after recovery = %d, err %v; want 120", got.DigestWindowMinutes, err)
			}
		})
	}
}

// Finish a group move after one reader has taken its database snapshot but before it checks the cache generation.
type afterDigestReadKey struct{}
type heldDigestStore struct{ *profileGroupStore }

func (st heldDigestStore) SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error) {
	digest, err := st.profileGroupStore.SettingsWithAttentionDigest(ctx, key, out)
	if after, ok := ctx.Value(afterDigestReadKey{}).(func()); ok && err == nil {
		after()
	}
	return digest, err
}

func TestConversationGroupsAtomicInFlightDigestRead(t *testing.T) {
	ctx := t.Context()
	st := heldDigestStore{newProfileGroupStore(t)}
	mustDo(t, st.PutAttentionDigest(ctx, 60))
	f := newFakeHub().withMachine()
	s := newServiceOnOpts(t, f, st, Options{Hub: groupObservingHub{f}})
	s.directions.after = newFakeClock().After
	port := workspaceConfigPort{s}
	if got, err := port.AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 60 {
		t.Fatalf("initial digest = %d, err %v; want 60", got.DigestWindowMinutes, err)
	}
	s.prefs.mu.Lock()
	s.prefs.at = time.Time{}
	s.prefs.mu.Unlock()
	moved := false
	readCtx := context.WithValue(ctx, afterDigestReadKey{}, sync.OnceFunc(func() {
		mustDo(t, st.PutAttentionDigest(ctx, 120)) // another writer; no assistant revision change
		st.FailKey(testDigestRow, errors.New("temporary digest read failure"))
		groupRequest(t, s, http.MethodPut, profileGroupMove, moveToTrip, http.StatusOK, true)
		moved = true
	}))
	defer st.FailKey(testDigestRow, nil)
	if got, err := port.AttentionPrefs(readCtx); !moved || !errors.Is(err, errAssistantSettingsUnread) {
		t.Fatalf("in-flight reader after group commit: moved=%v, digest=%d, err=%v; want unreadable", moved, got.DigestWindowMinutes, err)
	}
	last, ok := s.settingsLastGood(ctx)
	if !ok || len(last.ConversationGroups) != 2 || last.ConversationGroups[1].Tag != "trip" || last.todosV2DigestWindowMinutes() != 60 {
		t.Fatal("last-good readers lost the committed group or the last known digest during the outage")
	}
	st.FailKey(testDigestRow, nil)
	if got, err := port.AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 120 {
		t.Fatalf("digest after recovery = %d, err %v; want 120", got.DigestWindowMinutes, err)
	}
}

func TestConversationGroupsAtomicNoOpAndRefusals(t *testing.T) {
	st := &groupInterleavingStore{casTestStore: newCASTestStore()}
	ft := conversationGroupsAtomicFleet(t, st)
	full := []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10"}
	if _, err := ft.s.setConversationTags(t.Context(), "mac", "conv-b-0002", full, titleByUser); err != nil {
		t.Fatal(err)
	}
	before := groupCache(t, ft.s)
	profile, book := groupRow(t, st.casTestStore, settingsKey), groupRow(t, st.casTestStore, conversationTagsKey)
	groupRequest(t, ft.s, http.MethodPut, "conversation-groups", `{"expected_conversation_groups":`+planningSnapshot+`,"conversation_groups":`+planningSnapshot+`}`, http.StatusOK, false)
	groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusBadRequest, false)
	groupRequest(t, ft.s, http.MethodPut, movePath, `{"group":"removed","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"removed","color":"green"}]}`, http.StatusConflict, false)
	for _, body := range []string{`{"conversation_groups":[]}`, `{"conversation_groups":[],"expected_conversation_groups":null}`, `{"expected_conversation_groups":[]}`, `{"conversation_groups":null,"expected_conversation_groups":[]}`} {
		groupRequest(t, ft.s, http.MethodPut, "conversation-groups", body, http.StatusBadRequest, false)
	}
	if st.calls != 0 || !reflect.DeepEqual(profile, groupRow(t, st.casTestStore, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, st.casTestStore, conversationTagsKey)) || !reflect.DeepEqual(before, groupCache(t, ft.s)) {
		t.Fatal("refused or no-op operation changed a row, revision, cache or generation")
	}
	groupRequest(t, ft.s, http.MethodPut, "conversation-groups", `{"expected_conversation_groups":`+planningSnapshot+`,"conversation_groups":[]}`, http.StatusOK, true)
	groupRequest(t, ft.s, http.MethodPut, "conversation-groups", `{"expected_conversation_groups":[],"conversation_groups":[]}`, http.StatusOK, false)
	settings, _ := conversationGroupRows(t, st)
	if settings.ConversationGroups == nil || len(settings.ConversationGroups) != 0 {
		t.Fatal("explicit empty list did not survive the save")
	}
}

// An omitted/null expected list is not the empty list. Once [] is saved, old filter names no longer define groups.
func TestConversationGroupsAtomicExpectedSnapshot(t *testing.T) {
	base := newCASTestStore()
	st := &groupInterleavingStore{casTestStore: base}
	s := conversationGroupsAtomicFleet(t, st).s
	groupRequest(t, s, http.MethodPut, "conversation-groups", `{"expected_conversation_groups":`+planningSnapshot+`,"conversation_groups":[]}`, http.StatusOK, true)
	profile, book, cache := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey), groupCache(t, s)
	for _, tc := range []struct{ method, path, fields string }{
		{http.MethodPut, movePath, `"group":"trip"`},
		{http.MethodPost, "conversation-groups/rename", `"from":"planning","to":"plans"`},
	} {
		for _, extra := range []string{"", `,"expected_conversation_groups":null`} {
			groupRequest(t, s, tc.method, tc.path, "{"+tc.fields+extra+"}", http.StatusBadRequest, false)
		}
		groupRequest(t, s, tc.method, tc.path, "{"+tc.fields+`,"expected_conversation_groups":`+planningSnapshot+"}", http.StatusConflict, false)
	}
	groupRequest(t, s, http.MethodPost, "conversation-groups/rename", `{"from":"planning","to":"plans","expected_conversation_groups":[]}`, http.StatusNotFound, false)
	if st.calls != 1 || !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) || !reflect.DeepEqual(cache, groupCache(t, s)) {
		t.Fatal("a refused snapshot wrote or populated state")
	}
	groupRequest(t, s, http.MethodPut, movePath, `{"group":"trip","expected_conversation_groups":[]}`, http.StatusOK, true)
	settings, tags := conversationGroupRows(t, base)
	if !slices.Equal(settings.ConversationGroups, []assistantwire.ConversationGroup{{Tag: "trip", Color: "blue"}}) || !slices.Equal(tags["conv-b-0002"].Tags, []string{"planning", "keep", "trip"}) {
		t.Fatalf("move from explicit []: groups %v tags %v", settings.ConversationGroups, tags["conv-b-0002"])
	}
}

// Routing and admission must not load a cold tag/profile cache, nor refresh the expiry or contents of a stale one.
func TestConversationGroupsAtomicColdRefusal(t *testing.T) {
	for _, cold := range []bool{true, false} {
		name := "expired profile"
		if cold {
			name = "cold profile"
		}
		t.Run(name, func(t *testing.T) {
			st := newCASTestStore()
			s := conversationGroupsAtomicFleet(t, st).s
			s.prefs.mu.Lock()
			if cold {
				s.prefs.cached = nil
			}
			s.prefs.at = time.Time{}
			s.prefs.mu.Unlock()
			s.tags.mu.Lock()
			s.tags.m, s.tags.loaded = nil, false
			s.tags.mu.Unlock()
			profile, book, cache := groupRow(t, st, settingsKey), groupRow(t, st, conversationTagsKey), groupCache(t, s)
			groupRequest(t, s, http.MethodPut, movePath, `{"group":"trip","expected_conversation_groups":[]}`, http.StatusConflict, false)
			st.FailPuts(errors.New("cannot save groups or tags"))
			groupRequest(t, s, http.MethodPut, movePath, moveToTrip, http.StatusInternalServerError, false)
			groupTagRequest(t, s, "conv-b-0002", `{"tags":["new"]}`, http.StatusInternalServerError, false)
			if !reflect.DeepEqual(profile, groupRow(t, st, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, st, conversationTagsKey)) || !reflect.DeepEqual(cache, groupCache(t, s)) {
				t.Fatal("rejected writes changed or refreshed the profile or tag book")
			}
		})
	}
}

func TestConversationGroupsAtomicUsesCapturedMachine(t *testing.T) {
	const id = "conv-a-0001"
	for _, name := range []string{"move", "tags"} {
		t.Run(name, func(t *testing.T) {
			st := newCASTestStore()
			s := conversationGroupsAtomicFleet(t, st).s
			v, _ := conversationGroupRows(t, st)
			v.MainMachineID = "other-machine" // another manager rebound the main chat while this Service's cache was fresh
			if err := st.PutSetting(t.Context(), settingsKey, v); err != nil {
				t.Fatal(err)
			}
			if name == "move" {
				groupRequest(t, s, http.MethodPut, "conversations/"+id+"/group", moveToTrip, http.StatusOK, true)
			} else {
				groupTagRequest(t, s, id, `{"tags":["new"]}`, http.StatusOK, true)
			}
			_, book := conversationGroupRows(t, st)
			if rec := book[id]; rec == nil || rec.MachineID != v.MainMachineID {
				t.Fatalf("record belongs to the old route: %+v", rec)
			}
			if rev, ok, err := st.SettingWithRevision(t.Context(), deletedConversationsKey, new(json.RawMessage)); err != nil || ok || rev != 0 {
				t.Fatalf("guarding an absent deletion ledger created it: present=%v rev=%d err=%v", ok, rev, err)
			}
		})
	}
}

// Two manager processes can serve requests for the same database. The ordinary writer has its own caches and locks.
// Run the winning move inside the losing writer's storage call, after it chose what to save.
func TestConversationGroupsAtomicOrdinaryWriters(t *testing.T) {
	for _, tc := range []struct{ name, path, body string }{
		{"profile", "/api/v1/assistant", `{"notes":"losing edit"}`},
		{"tags", "/api/v1/assistant/conversations/conv-a-0001/tags", `{"tags":["personal"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newCASTestStore()
			winner := conversationGroupsAtomicFleet(t, base).s
			st := &groupInterleavingStore{casTestStore: base}
			loser := seedTagsFleet(t, newFleetTestOn(t, st, func(o *Options) { o.Hub = groupObservingHub{o.Hub} })).s
			if _, ok := loser.conversationTagsRecords(); !ok {
				t.Fatal("could not prime the second manager's tag book")
			}
			settleOriginsBackfill(t, loser)
			before := groupCache(t, loser)
			var profile, book groupStoredRow
			st.beforeCAS = func() {
				groupRequest(t, winner, http.MethodPut, movePath, moveToTrip, http.StatusOK, true)
				profile, book = groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
			}
			ordinaryGroupRefusal(t, loser, http.MethodPut, tc.path, tc.body)
			if st.calls != 1 || !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) || !reflect.DeepEqual(before, groupCache(t, loser)) {
				t.Fatal("losing ordinary writer changed durable rows, revisions, or its caches")
			}
		})
	}
}

func ordinaryGroupRefusal(t *testing.T, s *Service, method, path, body string) {
	t.Helper()
	w, n := observedGroupHTTP(t, s, method, path, body)
	if w.Code != http.StatusConflict {
		t.Fatalf("%s %s: got HTTP %d, want conflict", method, path, w.Code)
	}
	n.Lock()
	defer n.Unlock()
	if len(n.managers) != 0 || n.snapshots != 0 {
		t.Fatalf("refused %s published %d snapshots and notified %v", path, n.snapshots, n.managers)
	}
}

func TestConversationGroupsAtomicRejectProfileEcho(t *testing.T) {
	base := newCASTestStore()
	winner := conversationGroupsAtomicFleet(t, base).s
	other := newFleetTestOn(t, base, func(o *Options) { o.Hub = groupObservingHub{o.Hub} }).s
	old := serveAs(other, roleFull, http.MethodGet, "/api/v1/assistant", "")
	var view struct {
		Groups json.RawMessage `json:"conversation_groups"`
	}
	if old.Code != http.StatusOK || json.Unmarshal(old.Body.Bytes(), &view) != nil || len(view.Groups) == 0 {
		t.Fatal("second manager could not read the old group list")
	}
	groupRequest(t, winner, http.MethodPut, movePath, moveToTrip, http.StatusOK, true)
	profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
	before := groupCache(t, other)
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		for _, groups := range []string{string(view.Groups), "null", "[]"} {
			ordinaryGroupRefusal(t, other, method, "/api/v1/assistant", `{"notes":"not saved","conversation_groups":`+groups+`}`)
		}
	}
	if !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) || !reflect.DeepEqual(before, groupCache(t, other)) {
		t.Fatal("a rejected profile echo changed rows, revisions or cache")
	}
	if w := serveAs(other, roleFull, http.MethodPatch, "/api/v1/assistant", `{"notes":"new note"}`); w.Code != http.StatusOK {
		t.Fatalf("unrelated profile edit: HTTP %d", w.Code)
	}
	settings, _ := conversationGroupRows(t, base)
	if settings.Notes == nil || *settings.Notes != "new note" || len(settings.ConversationGroups) != 2 || settings.ConversationGroups[1].Tag != "trip" || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) {
		t.Fatal("fresh unrelated edit did not preserve the winning move")
	}
}

func TestConversationGroupsAtomicManagerCapability(t *testing.T) {
	for _, tc := range []struct {
		name    string
		store   Store
		capable bool
	}{
		{"revision store", newCASTestStore(), true}, {"batch-only store", newFleetMem(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := conversationGroupsAtomicFleet(t, tc.store)
			w := serveAs(ft.s, roleFull, http.MethodGet, "/api/v1/assistant", "")
			var view struct {
				Manager     string `json:"manager"`
				Conditional *bool  `json:"conversation_groups_conditional"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Manager != ft.s.managerIdentity() || view.Conditional == nil || *view.Conditional != tc.capable {
				t.Fatalf("capability: HTTP %d, view %+v", w.Code, view)
			}
			if tc.capable {
				return
			}
			before, tags := conversationGroupRows(t, tc.store)
			cache := groupCache(t, ft.s)
			// Even an exact no-op must not acknowledge conditional support on a batch-only manager.
			groupRequest(t, ft.s, http.MethodPut, "conversation-groups", `{"conversation_groups":`+planningSnapshot+`,"expected_conversation_groups":`+planningSnapshot+`}`, http.StatusInternalServerError, false)
			groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusInternalServerError, false)
			groupRequest(t, ft.s, http.MethodPost, "conversation-groups/rename", `{"from":"planning","to":"trip","expected_conversation_groups":[{"tag":"planning","color":"blue"}]}`, http.StatusInternalServerError, false)
			after, nextTags := conversationGroupRows(t, tc.store)
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(tags, nextTags) || !reflect.DeepEqual(cache, groupCache(t, ft.s)) {
				t.Fatal("batch-only manager changed durable or cached state")
			}
		})
	}
}

func groupTagRequest(t *testing.T, s *Service, id, body string, status int, changed bool) {
	t.Helper()
	w, n := observedGroupHTTP(t, s, http.MethodPut, "/api/v1/assistant/conversations/"+id+"/tags", body)
	if w.Code != status {
		t.Fatalf("PUT conversation tags: got %d, want %d: %s", w.Code, status, w.Body)
	}
	if status == http.StatusOK {
		var answer struct {
			Changed bool `json:"changed"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Changed != changed {
			t.Fatalf("PUT conversation tags: expected changed=%v; got %s", changed, w.Body)
		}
	}
	wantSnapshots := 0
	if changed {
		wantSnapshots = 1
	}
	n.wantTagPublication(t, wantSnapshots)
}

func (n *groupNotifications) wantTagPublication(t *testing.T, snapshots int) {
	t.Helper()
	n.Lock()
	defer n.Unlock()
	if n.snapshots != snapshots || len(n.managers) != 0 {
		t.Fatalf("published %d snapshots and notified %v; want %d snapshots and no settings event", n.snapshots, n.managers, snapshots)
	}
}

func deletedConversationRows(machine, id string) map[string]deletedConversation {
	return map[string]deletedConversation{
		runtimeListID(machine, id): {Machine: machine, ID: id, At: time.Now().UTC()},
	}
}

// Both conversation mutation routes must reject a tombstone read during route admission. This is deliberately tested
// through Service.ServeHTTP: a helper-level tags write must not accidentally bypass the 410 refusal.
func TestConversationGroupsAtomicRejectExistingTombstone(t *testing.T) {
	base := newCASTestStore()
	st := &groupInterleavingStore{casTestStore: base}
	ft := conversationGroupsAtomicFleet(t, st)
	if err := base.PutSetting(t.Context(), deletedConversationsKey, deletedConversationRows("mac", "conv-b-0002")); err != nil {
		t.Fatal(err)
	}
	profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
	before := groupCache(t, ft.s)
	groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusGone, false)
	groupTagRequest(t, ft.s, "conv-b-0002", `{"tags":["personal"]}`, http.StatusGone, false)
	if st.calls != 0 {
		t.Fatalf("tombstone admission reached CAS %d times", st.calls)
	}
	if !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) {
		t.Fatal("tombstone admission changed a durable group row")
	}
	if !reflect.DeepEqual(before, groupCache(t, ft.s)) {
		t.Fatal("tombstone admission changed a cache or generation")
	}
}

// A deletion can commit after a mutation has captured profile/tag/deletion revisions. The deletion revision is an
// expected-only key in the same CAS, so both the move and ordinary tag route must lose with 409 and publish nothing.
func TestConversationGroupsAtomicRejectDeletionAfterCapturedRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{name: "move", path: movePath, body: moveToTrip},
		{name: "tags", path: "/api/v1/assistant/conversations/conv-b-0002/tags", body: `{"tags":["personal"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newCASTestStore()
			st := &groupInterleavingStore{casTestStore: base}
			ft := conversationGroupsAtomicFleet(t, st)
			profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
			before := groupCache(t, ft.s)
			st.beforeCAS = func() {
				if err := base.PutSetting(t.Context(), deletedConversationsKey, deletedConversationRows("mac", "conv-b-0002")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "move" {
				groupRequest(t, ft.s, http.MethodPut, tc.path, tc.body, http.StatusConflict, false)
			} else {
				groupTagRequest(t, ft.s, "conv-b-0002", tc.body, http.StatusConflict, false)
			}
			if st.calls != 1 {
				t.Fatalf("CAS calls = %d, want one", st.calls)
			}
			if !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) {
				t.Fatal("a deletion race changed a durable profile or tag row")
			}
			if !reflect.DeepEqual(before, groupCache(t, ft.s)) {
				t.Fatal("a deletion race changed a cache or generation")
			}
			var deleted map[string]deletedConversation
			if ok, err := base.Setting(t.Context(), deletedConversationsKey, &deleted); err != nil || !ok || len(deleted) != 1 {
				t.Fatalf("deletion writer did not commit its tombstone: present=%v err=%v rows=%v", ok, err, deleted)
			}
		})
	}
}

// DELETE commits its tombstone before removing tags. At the tag CAS, inject a sibling edit from another Service
// or a storage failure. Retrying the same DELETE must preserve both the original tombstone and the surviving record.
func TestConversationGroupsAtomicDeleteCleanupRetry(t *testing.T) {
	const id, sibling = "conv-b-0002", "conv-a-0001"
	const path = "/api/v1/assistant/conversations/" + id
	const body = `{"machine_id":"mac"}`
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"sibling edit", http.StatusConflict}, {"save failure", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newCASTestStore()
			other := conversationGroupsAtomicFleet(t, base).s
			st := &groupInterleavingStore{casTestStore: base}
			s := seedTagsFleet(t, newFleetTestOn(t, st, func(o *Options) { o.Hub = groupObservingHub{o.Hub} })).s
			settleOriginsBackfill(t, s)
			if _, ok := s.conversationTagsRecords(); !ok {
				t.Fatal("could not load tags for the deleting manager")
			}
			before := groupCache(t, s)
			profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
			wantBook := book
			var tombstone groupStoredRow
			st.beforeCAS = func() {
				tombstone = groupRow(t, base, deletedConversationsKey)
				var deleted map[string]deletedConversation
				if err := json.Unmarshal(tombstone.value, &deleted); err != nil || deleted[runtimeListID("mac", id)].ID != id {
					t.Fatalf("tag cleanup ran before the tombstone was saved: %v", deleted)
				}
				if tc.status == http.StatusConflict {
					groupTagRequest(t, other, sibling, `{"tags":["on another device"]}`, http.StatusOK, true)
					wantBook = groupRow(t, base, conversationTagsKey)
				} else {
					base.FailPuts(errors.New("cannot save tags"))
				}
			}
			w, events := observedGroupHTTP(t, s, http.MethodDelete, path, body)
			if w.Code != tc.status {
				t.Fatalf("first DELETE: HTTP %d (%s), want %d", w.Code, w.Body, tc.status)
			}
			events.wantTagPublication(t, 0)
			if st.calls != 1 || !maps.Equal(st.expected, map[string]int64{settingsKey: profile.revision, conversationTagsKey: book.revision}) || !slices.Equal(st.valueKeys, []string{conversationTagsKey}) {
				t.Fatalf("cleanup: calls=%d expected=%v values=%v", st.calls, st.expected, st.valueKeys)
			}
			if !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(wantBook, groupRow(t, base, conversationTagsKey)) || !reflect.DeepEqual(before, groupCache(t, s)) {
				t.Fatal("failed cleanup changed a group row, its revision, or the deleting manager's caches")
			}
			_, tags := conversationGroupRows(t, base)
			survivor := tags[sibling]
			if survivor == nil || tags[id] == nil {
				t.Fatalf("unexpected tags before retry: %v", tags)
			}
			base.FailPuts(nil)
			st.beforeCAS = nil
			w, events = observedGroupHTTP(t, s, http.MethodDelete, path, body)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
				t.Fatalf("retry DELETE: HTTP %d %s", w.Code, w.Body)
			}
			events.wantTagPublication(t, 1)
			_, tags = conversationGroupRows(t, base)
			after, saved := groupCache(t, s), groupRow(t, base, conversationTagsKey)
			if st.calls != 2 || st.expected[conversationTagsKey] != wantBook.revision || saved.revision != wantBook.revision+1 || len(tags) != 1 || !reflect.DeepEqual(tags[sibling], survivor) {
				t.Fatalf("retry did not remove only the target: calls=%d revision=%d tags=%v", st.calls, saved.revision, tags)
			}
			if !reflect.DeepEqual(tombstone, groupRow(t, base, deletedConversationsKey)) || !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || after.generation != before.generation || !after.loaded || !bytes.Equal(after.tags, saved.value) {
				t.Fatal("retry changed the tombstone or profile, or did not install the saved tag book")
			}
		})
	}
}

// physicalAliases is part of deletion identity: a tombstone stored under an absorbed physical id still refuses a
// mutation routed through the canonical id.
type groupAliasDevices struct {
	*fleetDevs
	aliases map[string][]string
}

func (d *groupAliasDevices) PhysicalAliases(id string) []string {
	return slices.Clone(d.aliases[id])
}

func TestConversationGroupsAtomicRejectPhysicalAliasTombstone(t *testing.T) {
	base := newCASTestStore()
	ft := conversationGroupsAtomicFleet(t, base)
	ft.s.devs = &groupAliasDevices{fleetDevs: ft.d, aliases: map[string][]string{"mac": {"mac", "old-mac"}}}
	if err := base.PutSetting(t.Context(), deletedConversationsKey, deletedConversationRows("old-mac", "conv-b-0002")); err != nil {
		t.Fatal(err)
	}
	profile, book := groupRow(t, base, settingsKey), groupRow(t, base, conversationTagsKey)
	before := groupCache(t, ft.s)
	groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusGone, false)
	if !reflect.DeepEqual(profile, groupRow(t, base, settingsKey)) || !reflect.DeepEqual(book, groupRow(t, base, conversationTagsKey)) || !reflect.DeepEqual(before, groupCache(t, ft.s)) {
		t.Fatal("alias tombstone changed group state")
	}
}
