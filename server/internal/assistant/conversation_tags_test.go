//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type groupCacheState struct {
	gen                   uint64
	at                    time.Time
	profile, book, digest string
	loaded                bool
}

// A GET, savedSettings or Records here would refresh the very state these tests check.
func groupCache(t *testing.T, s *Service) groupCacheState {
	t.Helper()
	records, loaded := s.tags.Cached()
	s.prefs.mu.Lock()
	defer s.prefs.mu.Unlock()
	var digest *int
	if s.prefs.cached != nil {
		digest = s.prefs.cached.Value().attentionDigest
	}
	return groupCacheState{s.prefs.gen, s.prefs.at, g.JSON(t, s.prefs.cached), g.JSON(t, records), g.JSON(t, digest), loaded}
}
func (before groupCacheState) unchanged(t *testing.T, s *Service) {
	t.Helper()
	if after := groupCache(t, s); before != after {
		t.Fatalf("cache changed without a commit: before=%+v after=%+v", before, after)
	}
}
func primeGroupCache(t *testing.T, s *Service) groupCacheState {
	t.Helper()
	_, profile := s.savedSettings(t.Context())
	_, tags := s.conversationTagsRecords()
	if !profile || !tags {
		t.Fatal("could not prime profile and tags")
	}
	return groupCache(t, s)
}
func groupManager(t *testing.T, st Store) *Service {
	t.Helper()
	n := g.Inventory("server", g.Main, g.Other)
	s := New(Options{Hub: g.ObservedHub{Hub: n}, Store: func() Store { return st }, ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf)})
	s.directions.after = newFakeClock().After
	return s
}

func TestConversationGroupsAtomicCache(t *testing.T) {
	for _, mode := range []string{"success", "profile", "tags", "failure"} {
		t.Run(mode, func(t *testing.T) {
			st := new(g.Store)
			g.Seed(t, st, "server")
			s := groupManager(t, st)
			before := primeGroupCache(t, s)
			g.RaceMove(t, st, s, mode)
			if mode != "success" {
				before.unchanged(t, s)
				return
			}
			after, rows := groupCache(t, s), g.Pair(t, st)
			if after.gen != before.gen+1 || !after.loaded || after.profile != rows[0].JSON || after.book != rows[1].JSON {
				t.Fatal("move must install the committed pair exactly once")
			}
		})
	}
}

func TestConversationGroupsAtomicRefusalCaches(t *testing.T) {
	for _, run := range g.RefusalSchedules() {
		t.Run(run.Name, func(t *testing.T) {
			st := new(g.Store)
			var store Store = st
			if run.BatchOnly {
				store = new(platformtest.MemStore)
			}
			g.Seed(t, store, "server")
			s := groupManager(t, store)
			if run.Alias != "" {
				s.devs = g.Inventory("server", g.Main, g.Other).Fleet("server", run.Alias)
			}
			if run.PrimeTags {
				primeGroupCache(t, s)
			} else if run.PrimeProfile {
				s.savedSettings(t.Context())
				s.prefs.mu.Lock()
				s.prefs.at = time.Time{}
				s.prefs.mu.Unlock()
			}
			refuse := run.Prepare(t, st, s, groupManager(t, store), "server")
			before, checkRows := groupCache(t, s), g.UnchangedRows(t, store)
			if !run.PrimeTags && (before.loaded || (before.profile != "null") != run.PrimeProfile || !before.at.IsZero()) {
				t.Fatal("expected cold tags and a cold or expired profile")
			}
			refuse()
			before.unchanged(t, s)
			checkRows()
		})
	}
}

func TestConversationGroupsAtomicDeleteCleanupCache(t *testing.T) {
	for _, sibling := range []bool{true, false} {
		st := new(g.Store)
		g.Seed(t, st, "server")
		s := groupManager(t, st)
		before := primeGroupCache(t, s)
		attempt := g.FailCleanup(t, st, s, groupManager(t, st), "server", sibling)
		before.unchanged(t, s)
		saved := attempt.Retry(t, st, s)
		after := groupCache(t, s)
		if before.gen != after.gen || !after.loaded || after.book != saved.JSON {
			t.Fatal("retry bumped profile generation or failed to install the saved book")
		}
	}
}

func TestConversationGroupsPostgresRefusalCaches(t *testing.T) {
	for _, mode := range []string{"reject book", "competing writer"} {
		t.Run(mode, func(t *testing.T) {
			freshDatabases(t)
			d, obs, url := openObservedTestDB(t)
			st := repositorystore.New(d)
			g.Seed(t, st, "server")
			s := groupManager(t, st)
			before := primeGroupCache(t, s)
			original := g.ObservedPair(t, obs)
			if mode == "reject book" {
				drop := g.RejectTrip(t, obs)
				new(g.Trace).Edit(t, s, "PUT", g.Move, g.Trip, 500, false)
				if g.ObservedPair(t, obs) != original {
					t.Fatal("failed tag write changed a row")
				}
				drop()
			} else {
				won, res := g.BlockedMove(t, s, obs, url)
				if res.Code != 409 || g.ObservedPair(t, obs) != won {
					t.Fatal("failed move lost the actual winner")
				}
			}
			before.unchanged(t, s)
		})
	}
}

func TestProfileGroupWritersRefusalCaches(t *testing.T) {
	for _, w := range g.Writers() {
		t.Run(w.Name, func(t *testing.T) {
			if w.Path == g.Attention && !taskWorkspaceCompiled() {
				t.Skip("task-workspace not compiled")
			}
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			g.SeedSideRows(t, st)
			s := groupManager(t, st)
			before := primeGroupCache(t, s)
			w.Lose(t, st, s, groupManager(t, st), "server")
			before.unchanged(t, s)
		})
	}
}

func TestProfileGroupWritersStandaloneDigest(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		st := new(g.CompositeStore)
		g.Seed(t, st, "server")
		var store Store = st
		if legacy {
			store = struct {
				Store
				settings.DigestStore
			}{st, st}
		}
		s := groupManager(t, store)
		ctx := t.Context()
		_, err := s.updateAttentionDigest(ctx, 60, false, new(30))
		mustDo(t, err)
		var profile Settings
		digest, err := st.SettingsWithAttentionDigest(ctx, settings.ProfileKey, &profile)
		if err != nil || digest != nil || profile.todosV2DigestWindowMinutes() != 60 {
			t.Fatal("older client must update only the legacy field before the first workspace save")
		}
		before := g.ReadRow(t, st, settings.ProfileKey)
		if got, err := (workspaceConfigPort{s}).SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
			t.Fatalf("workspace save: %v, %v", got, err)
		}
		_, err = s.updateAttentionDigest(ctx, 0, false, new(120))
		mustDo(t, err)
		digest, err = st.SettingsWithAttentionDigest(ctx, settings.ProfileKey, &profile)
		if err != nil || digest == nil || *digest != 0 || g.ReadRow(t, st, settings.ProfileKey) != before {
			t.Fatal("standalone save must not rewrite the profile")
		}
	}
}

// An obsolete read must not replace the newer group list or mark its last-good digest fresh.
func TestConversationGroupsAtomicInFlightDigestRead(t *testing.T) {
	for _, run := range g.HeldReads() {
		t.Run(run.Name, func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			g.Put(t, st, g.DigestRow, 60)
			s := groupManager(t, st)
			ctx, port := t.Context(), workspaceConfigPort{s}
			if got, err := port.AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 60 {
				t.Fatalf("initial digest %v, err %v", got, err)
			}
			before := groupCache(t, s)
			s.prefs.mu.Lock()
			s.prefs.at = time.Time{}
			s.prefs.mu.Unlock()
			got, err := port.AttentionPrefs(run.Arm(t, st, s).Context(ctx))
			if after := groupCache(t, s); after.gen != before.gen+uint64(run.Rounds) {
				t.Fatalf("generation %d -> %d for %d commits", before.gen, after.gen, run.Rounds)
			}
			if !run.Recovered {
				if !errors.Is(err, errAssistantSettingsUnread) {
					t.Fatalf("stale reader returned %v, %v", got, err)
				}
				last, ok := s.settingsLastGood(ctx)
				if !ok || g.JSON(t, last.ConversationGroups) != run.Groups || last.todosV2DigestWindowMinutes() != 60 {
					t.Fatal("outage lost the last committed groups or last-good digest")
				}
				st.FailKey(g.DigestRow, nil)
				got, err = port.AttentionPrefs(ctx)
			}
			if err != nil || got.DigestWindowMinutes != run.Minutes {
				t.Fatalf("recovered digest %v, err %v; want %d", got, err, run.Minutes)
			}
		})
	}
}

func TestConversationGroupsAtomicMoveDigestCache(t *testing.T) {
	for _, order := range g.DigestOrders() {
		t.Run(string(order), func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			g.Put(t, st, g.DigestRow, 60)
			s, other := groupManager(t, st), groupManager(t, st)
			before := primeGroupCache(t, s)
			port := workspaceConfigPort{s}
			ctx := t.Context()
			p, check := order.Arm(t, st, func() {
				if groupCache(t, s).digest != "60" {
					t.Fatal("capture must not refresh cached digest")
				}
			}, func(local bool) {
				target := other
				if local {
					target = s
				}
				if got, err := (workspaceConfigPort{target}).SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
					t.Fatalf("interleaved digest save: %v, %v", got, err)
				}
			})
			p.OnSettings = func(ctx context.Context) {
				got, err := port.AttentionPrefs(ctx)
				if order == g.Unreadable {
					if !errors.Is(err, errAssistantSettingsUnread) {
						t.Fatalf("outage returned %v,%v", got, err)
					}
					st.FailSettings(nil)
				} else if err != nil || got.DigestWindowMinutes != 120 {
					t.Fatalf("first notification: %v, %v", got, err)
				}
			}
			p.Edit(t, s, "PUT", g.Move, g.Trip, 200, true)
			check()
			want := before.gen + 1
			if order == g.SameService {
				want++
			}
			after := groupCache(t, s)
			if after.digest != "120" || after.gen != want {
				t.Fatal("move lost the latest digest or advanced the generation twice")
			}
		})
	}
}

func TestProfileGroupWritersDirectionAndRotation(t *testing.T) {
	for _, mode := range []string{"outside binding", "ordinary archive", "active direction archive", "idle rotation"} {
		t.Run(mode, func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			s := groupManager(t, st)
			f := newFakeHub().withMachine()
			var writes, sides []string
			var lose func(*g.Trace)
			var privateCheck func()
			switch mode {
			case "outside binding":
				old := db.OutsideDirection{MachineID: "server", SessionID: "old-agent"}
				g.Put(t, st, directionsKey, map[string]*direction{"old": {Name: "Old", By: directionByUser}})
				g.Put(t, st, g.BindingsRow, map[string]db.OutsideDirection{"old": old})
				f.hello.KB = &KBSettings{}
				f.setSessions("server", proto.Session{MachineID: "server", SessionID: "agent"})
				s = newServiceOnOpts(t, f, st, Options{Hub: g.ObservedHub{Hub: f}, KB: &knowledge.Options{Dir: t.TempDir()}})
				t.Cleanup(s.knowledge.End)
				_, err := kbEng(t, s).Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"})
				mustDo(t, err)
				if d := s.directionOf("old"); d == nil || d.Outside == nil {
					t.Fatal("could not prime the old direction")
				}
				sides = []string{directionsKey, g.BindingsRow}
				writes = []string{settings.ProfileKey, directionsKey, g.BindingsRow}
				lose = func(p *g.Trace) {
					p.Refusal(t, s, "POST", g.Root+"/directions", `{"name":"New","project":"release","machine_id":"server","session_id":"agent"}`)
				}
				privateCheck = func() {
					s.directions.mu.Lock()
					defer s.directions.mu.Unlock()
					if len(s.directions.m) != 1 || s.directions.m["old"].Outside.SessionID != old.SessionID {
						t.Fatal("refused creation changed the in-memory directions")
					}
				}
			case "idle rotation":
				s = newServiceOnOpts(t, f, st, Options{Hub: g.ObservedHub{Hub: f}})
				now := time.Now().UTC().Truncate(time.Second)
				row := idleRotationFixture(t, s, f, now)
				row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
				f.setSessions("server", row)
				g.Put(t, st, archivedKey, map[string]*convArchived{"older": {MachineID: "server"}})
				g.Put(t, st, mainHandoffKey, mainHandoff{From: "older", Summary: "Previous summary"})
				sides = []string{archivedKey, mainHandoffKey}
				writes = []string{settings.ProfileKey, archivedKey, mainHandoffKey}
				lose = func(p *g.Trace) {
					if old, err := s.rotateMainIfIdle(p.Context(t.Context()), now, &mainRotationHistory{}); old != "" || !errors.Is(err, settings.ErrProfileConflict) {
						t.Fatalf("rotation returned %q,%v", old, err)
					}
				}
				privateCheck = func() {
					if s.isArchived(row.SessionID) || s.loadHandoff(t.Context()).From != "older" {
						t.Fatal("refused rotation archived the active main or replaced its handoff")
					}
				}
			default:
				writes = []string{archivedKey}
				if mode == "active direction archive" {
					v := g.Read[Settings](t, st, settings.ProfileKey)
					v.Leaders = []string{g.Other}
					g.Put(t, st, settings.ProfileKey, v)
					writes = append(writes, settings.ProfileKey)
				}
				g.Put(t, st, archivedKey, map[string]*convArchived{"old": {MachineID: "server"}})
				g.Put(t, st, directionsKey, map[string]*direction{g.Other: {MachineID: "server"}})
				g.Put(t, st, supervisionRolesKey, map[string]string{supervisionRoleKey("server", g.Other): "leader"})
				if !s.isArchived("old") || s.directionOf(g.Other) == nil {
					t.Fatal("could not prime archive and directions")
				}
				sides = []string{archivedKey, directionsKey, supervisionRolesKey}
				lose = func(p *g.Trace) { p.Refusal(t, s, "POST", g.Root+"/conversations/"+g.Other+"/archive", "") }
				privateCheck = func() {
					if s.isArchived(g.Other) || s.directionOf(g.Other).RoleInEffect != "" {
						t.Fatal("refused archive changed direction or archive cache")
					}
				}
			}
			before := primeGroupCache(t, s)
			g.LosingWriter(t, st, groupManager(t, st), "server", map[string]int64{settings.ProfileKey: g.ReadRow(t, st, settings.ProfileKey).Rev}, writes, sides, lose)
			before.unchanged(t, s)
			privateCheck()
		})
	}
}

func rowByID(list []proto.Session, id string) proto.Session {
	for _, c := range list {
		if c.SessionID == id {
			return c
		}
	}
	return proto.Session{}
}
