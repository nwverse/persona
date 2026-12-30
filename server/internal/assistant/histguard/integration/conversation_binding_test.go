package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func readBindings(svc *assistant.Service, ctx context.Context, selected map[string]string) map[string]error {
	return svc.ConversationMemory().MemoryReadable(ctx, selected)
}

// bindDirections makes n directions of the project work and gives the selection of them.
func bindDirections(t *testing.T, store assistant.Store, n int) (map[string]string, []proto.Session) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	var leaders []string
	bindings, directions, selected := map[string]any{}, map[string]any{}, map[string]string{}
	var rows []proto.Session
	for i := range n {
		id := fmt.Sprintf("lead-%02d", i)
		leaders, selected[id] = append(leaders, id), "work"
		bindings[id] = map[string]any{"machine_id": "server", "project": "work", "by": "user", "at": at}
		directions[id] = map[string]any{"machine_id": "server", "by": "user", "at": at, "name": id}
		rows = append(rows, proto.Session{MachineID: "server", SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Rev: 1})
	}
	for key, value := range map[string]any{
		settings.ProfileKey: map[string]any{"machine_id": "server", "main": "main-root", "leaders": leaders},
		convproject.Key:     bindings, settings.DirectionsKey: directions,
	} {
		if err := store.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	return selected, rows
}

// countedStore counts the reads a binding check makes.
type countedStore struct {
	*db.DB
	reads atomic.Int64
}

func (s *countedStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.reads.Add(1)
	return s.DB.Setting(ctx, key, out)
}

func (s *countedStore) ConversationDeletion(ctx context.Context, machine, session string) (json.RawMessage, bool, error) {
	s.reads.Add(1)
	return s.DB.ConversationDeletion(ctx, machine, session)
}

func (s *countedStore) ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error) {
	s.reads.Add(1)
	return s.DB.ConversationDeletions(ctx, machine, sessions)
}

func (s *countedStore) InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	s.reads.Add(1)
	return s.DB.InfoCategories(ctx, kind, refs)
}

func (s *countedStore) ExtensionTrusts(ctx context.Context) (map[string]db.ExtensionTrust, error) {
	s.reads.Add(1)
	return s.DB.ExtensionTrusts(ctx)
}

func (s *countedStore) ConversationSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	s.reads.Add(1)
	return s.DB.ConversationSpaces(ctx, ids)
}

func TestConversationMemoryBindingReadsOnce(t *testing.T) {
	base := strings.TrimSpace(os.Getenv(dbtest.Env))
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	reads, unset := map[int]int64{}, db.DefaultExtensionTrustRevision
	for _, n := range []int{1, 6, 20} {
		dsn, drop, err := dbtest.Own(t.Context(), base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(drop)
		database, err := db.Open(t.Context(), dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Close)
		store := &countedStore{DB: database}
		selected, rows := bindDirections(t, store, n)
		var notes []db.ConversationSpace
		for _, row := range rows {
			notes = append(notes, db.ConversationSpace{MachineID: "server", SessionID: row.SessionID})
			if err := database.AddInfoCategories(t.Context(), db.InfoCategoryConversation, row.SessionID, []string{"finance"}, "model", "test"); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.NoteConversationSpaces(t.Context(), notes); err != nil {
			t.Fatal(err)
		}
		for i := range 35 { // the size of a ledger in use
			if err := database.PutConversationDeletion(t.Context(), "server", fmt.Sprintf("gone-%d", i), json.RawMessage(`{"machine_id":"server","session_id":"gone","at":"2026-12-01T00:00:00Z"}`)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.ReplaceExtensionTrust(t.Context(), "memory-engine", assistantwire.ExtensionTrustOwner, nil, "user", &unset); err != nil {
			t.Fatal(err)
		}
		h := newHistoryTestHarnessOn(t, store, func(_, method string, _ json.RawMessage) (json.RawMessage, error) {
			return nil, fmt.Errorf("unexpected node method %s", method)
		})
		h.devs.setSessions("server", rows)
		h.svc.SetExtensions(memoryWriterExtensions{})
		var took []time.Duration
		for range 41 {
			before, start := store.reads.Load(), time.Now()
			for id, err := range readBindings(h.svc, t.Context(), selected) {
				if err != nil {
					t.Fatal(id, err)
				}
			}
			took = append(took, time.Since(start))
			reads[n] = store.reads.Load() - before
		}
		first := took[0]
		slices.Sort(took)
		t.Logf("%d conversations: %d reads, first %v, p50 %v, p95 %v", n, reads[n], first, took[20], took[38])
	}
	if reads[1] != reads[6] || reads[6] != reads[20] {
		t.Fatalf("reads grow with the conversations: %v", reads)
	}
}

// bindingStore is memoryReadStore with a deletion ledger and reads that can fail.
type bindingStore struct {
	*memoryReadStore
	deleted map[string]bool
	failing string
}

func (s *bindingStore) ConversationDeletions(_ context.Context, _ string, sessions []string) (map[string]json.RawMessage, error) {
	if s.failing == "deletions" {
		return nil, errors.New("down")
	}
	out := map[string]json.RawMessage{}
	for _, id := range sessions {
		if s.deleted[id] {
			out[id] = json.RawMessage(`{}`)
		}
	}
	return out, nil
}

func (s *bindingStore) InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	if s.failing == "categories" {
		return nil, errors.New("down")
	}
	return s.memoryReadStore.InfoCategories(ctx, kind, refs)
}

func (s *bindingStore) ExtensionTrusts(ctx context.Context) (map[string]db.ExtensionTrust, error) {
	if s.failing == "trust" {
		return nil, errors.New("down")
	}
	return s.memoryReadStore.ExtensionTrusts(ctx)
}

// Each change applies to the very next check of a conversation already read as eligible.
func TestConversationMemoryBindingChangesApplyAtOnce(t *testing.T) {
	store := &bindingStore{memoryReadStore: &memoryReadStore{memHistoryLogicalStore: newMemHistoryLogicalStore(),
		categories: map[string][]string{"lead-01": {"finance"}}, trust: assistantwire.ExtensionTrustOwner}, deleted: map[string]bool{}}
	selected, rows := bindDirections(t, store, 6)
	h := newHistoryTestHarnessOn(t, store, func(_, method string, _ json.RawMessage) (json.RawMessage, error) {
		return nil, fmt.Errorf("unexpected node method %s", method)
	})
	h.devs.setSessions("server", rows)
	h.svc.SetExtensions(memoryWriterExtensions{})
	expect := func(when string, refused map[string]string) {
		t.Helper()
		for id, err := range readBindings(h.svc, t.Context(), selected) {
			class := refused[id]
			if class == "" {
				class = refused["all"]
			}
			if (err == nil) != (class == "") || err != nil && !strings.Contains(err.Error(), class) {
				t.Fatalf("%s: %s = %v, want %q", when, id, err, class)
			}
		}
	}
	expect("bound", nil)
	store.trust = "third_party"
	expect("trust withdrawn", map[string]string{"lead-01": "sensitive_not_granted"})
	store.trust = assistantwire.ExtensionTrustOwner
	expect("trust given again", nil)
	store.deleted["lead-02"] = true
	expect("deleted", map[string]string{"lead-02": "class=deleted"})
	delete(store.deleted, "lead-02")
	request := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/lead-03/project", strings.NewReader(`{"project":""}`))
	answer := httptest.NewRecorder()
	h.svc.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		t.Fatalf("unbind: %d %s", answer.Code, answer.Body)
	}
	unbound := map[string]string{"lead-03": "other_project_or_ended"}
	expect("unbound", unbound)
	delete(selected, "lead-03")
	selected["lead-04"] = "other"
	expect("another project", map[string]string{"lead-04": "other_project_or_ended"})
	selected["lead-04"] = "work"
	for failing, want := range map[string]map[string]string{
		"deletions": {"all": "class=deleted"}, "categories": {}, "trust": {"lead-01": "sensitive_not_granted"},
	} {
		store.failing = failing
		expect(failing+" unreadable", want)
	}
	store.failing, store.trust = "categories", "third_party"
	expect("categories unreadable without the owner's trust", map[string]string{"all": "sensitive_not_granted"})
}

func TestAutomaticOriginalConversations(t *testing.T) {
	for _, n := range []int{6, 500} {
		store := &bindingStore{memoryReadStore: &memoryReadStore{memHistoryLogicalStore: newMemHistoryLogicalStore(), trust: assistantwire.ExtensionTrustOwner}, deleted: map[string]bool{}}
		_, rows := bindDirections(t, store, n)
		h := newHistoryTestHarnessOn(t, store, func(_, method string, _ json.RawMessage) (json.RawMessage, error) {
			return nil, fmt.Errorf("unexpected node method %s", method)
		})
		for _, id := range []string{"main-root", "ordinary", "worker", "archived", "guest"} {
			row := rows[0]
			row.SessionID = id
			row.IsSubagent = id == "worker"
			row.Archived = id == "archived"
			if id == "guest" {
				row.OpenedBy = "guest"
			}
			rows = append(rows, row)
		}
		h.devs.setSessions("server", rows)
		h.svc.SetExtensions(memoryWriterExtensions{})
		read := h.svc.ConversationMemory().OriginalConversations
		start := time.Now()
		got := read(t.Context(), "")
		t.Logf("%d directions, background inventory %s", n, time.Since(start))
		if len(got) != n+2 || got["lead-00"].Project != "work" || got["main-root"].Machine != "server" || got["ordinary"].Machine != "server" || got["ordinary"].Project != "" {
			t.Fatalf("wrong roster size %d, ordinary %+v", len(got), got["ordinary"])
		}
		current := h.svc.ConversationMemory().OriginalCurrent
		start = time.Now()
		for range 10000 {
			if !current("lead-00", got["lead-00"]) || !current("ordinary", got["ordinary"]) {
				t.Fatal("stale local binding")
			}
		}
		t.Logf("%d directions, mean two local binding checks %s", n, time.Since(start)/10000)
		if len(read(t.Context(), "ordinary")) != 1 {
			t.Fatal("dispatch rejected")
		}
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/lead-00/project", strings.NewReader(`{"project":""}`))
		answer := httptest.NewRecorder()
		h.svc.ServeHTTP(answer, req)
		if answer.Code != http.StatusOK || current("lead-00", got["lead-00"]) {
			t.Fatal("stale grant after unbinding")
		}
		rows[0].Archived = true
		rows[1].SessionID = "new"
		h.devs.setSessions("server", rows)
		got = read(t.Context(), "")
		if got["lead-00"].Machine != "" || got["new"].Machine == "" {
			t.Fatal("stale roster")
		}
	}
}
