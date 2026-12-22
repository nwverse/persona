package memoryread

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type recordFileFixture struct {
	Name      string           `json:"name"`
	Content   string           `json:"content"`
	Card      *wire.MemoryCard `json:"card,omitempty"`
	UpdatedAt time.Time        `json:"updated_at"`
}

type recordHostFixture struct {
	RecordsHost
	dir            string
	engine         *kb.Engine
	files          map[string][]recordFileFixture
	ledger         []proto.AssistantEntry
	memoryError    bool
	revisionDelete bool
	knowledgeReads int
	memoryReads    int
	ledgerReads    int
	writes         []string
}

func (h *recordHostFixture) Spaces(context.Context) []wire.MemoryRecordRef {
	return []wire.MemoryRecordRef{{ID: "", Name: "Main"}, {ID: "private", Name: "Private"}}
}
func (h *recordHostFixture) Memory(_ context.Context, op map[string]any, out any) error {
	h.memoryReads++
	if h.memoryError {
		return errors.New("offline")
	}
	body, _ := json.Marshal(map[string]any{"files": h.files[op["space"].(string)], "supports_revision_delete": h.revisionDelete})
	return json.Unmarshal(body, out)
}
func (h *recordHostFixture) ListMemoryRecords(_ context.Context, _ proto.AssistantEntriesParams, _, _ string) (proto.AssistantEntriesResult, error) {
	h.ledgerReads++
	// Include rows outside the requested partition to pin the adapter's
	// own check, independently of the production SQL filter.
	return proto.AssistantEntriesResult{Entries: h.ledger}, nil
}
func (h *recordHostFixture) Knowledge(context.Context) (*kb.Engine, error) {
	h.knowledgeReads++
	if h.engine == nil {
		return nil, errors.New("knowledge unavailable")
	}
	return h.engine, nil
}
func (h *recordHostFixture) KnowledgeDir() string                   { return h.dir }
func (h *recordHostFixture) KnowledgeWritable(context.Context) bool { return true }
func (h *recordHostFixture) SourceConversationSpaces(_ context.Context, refs [][2]string) (map[[2]string]string, error) {
	spaces := make(map[[2]string]string)
	for _, ref := range refs {
		switch ref {
		case [2]string{"computer", "main-conversation"}:
			spaces[ref] = ""
		case [2]string{"computer", "private-conversation"}:
			spaces[ref] = "private"
		}
	}
	return spaces, nil
}
func (h *recordHostFixture) ConversationInSpace(ctx context.Context, space, machine, id string) bool {
	ref := [2]string{machine, id}
	spaces, _ := h.SourceConversationSpaces(ctx, [][2]string{ref})
	sourceSpace, known := spaces[ref]
	return known && sourceSpace == space
}
func (h *recordHostFixture) VisibleTodos(_ context.Context, ids []string) []wireids.TodoID {
	var out []wireids.TodoID
	for _, id := range ids {
		if id == "todo-matching" {
			out = append(out, wireids.TodoID(id))
		}
	}
	return out
}
func (h *recordHostFixture) EditMemory(_ context.Context, space, name string, edit wire.MemoryEdit) (json.RawMessage, error) {
	h.writes = append(h.writes, "edit:"+space+":"+name)
	for _, f := range h.files[space] {
		if f.Name == name && f.Card != nil && f.Card.Revision == edit.Revision {
			f.Card.Body, f.Card.Revision = *edit.Body, "new-revision"
			return nil, nil
		}
	}
	return nil, errRecordChanged
}
func (h *recordHostFixture) ForgetMemory(_ context.Context, space, name, revision string) error {
	h.writes = append(h.writes, "forget:"+space+":"+name)
	h.files[space] = slices.DeleteFunc(h.files[space], func(f recordFileFixture) bool {
		return f.Name == name && f.Card != nil && f.Card.Revision == revision
	})
	return nil
}
func (h *recordHostFixture) MarkMemoryRecordWrong(_ context.Context, space, id string) error {
	h.writes = append(h.writes, "wrong:"+space+":"+id)
	for i := range h.ledger {
		if string(h.ledger[i].ID) == id && h.ledger[i].OriginSpace == space {
			h.ledger[i].Status = proto.AssistantEntryStatusWrong
		}
	}
	return nil
}

func (h *recordHostFixture) ChangeLesson(e *kb.Engine, project, id, text string, forget bool) error {
	return knowledge.ChangeProjectLesson(e, project, id, text, forget)
}

func newRecordFixture(t *testing.T) (*recordHostFixture, *http.ServeMux) {
	t.Helper()
	dir := t.TempDir()
	store, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &recordHostFixture{dir: dir, engine: &kb.Engine{Store: store}, files: map[string][]recordFileFixture{}, revisionDelete: true}
	for _, slug := range []string{"alpha", "beta", "sensitive"} {
		p := &kb.Project{Slug: slug, Name: slug, Status: "active"}
		if slug == "sensitive" {
			p.SensitiveCategories = []string{"health"}
		}
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	h.files[""] = []recordFileFixture{
		{Name: memoryIndexFile, Content: "index"},
		{Name: "main.md", Card: &wire.MemoryCard{Title: "Main note", Body: "Main memory", Revision: "main-revision"}, UpdatedAt: at},
	}
	h.files["private"] = []recordFileFixture{{Name: "main.md", Card: &wire.MemoryCard{Title: "Private note", Body: "Private memory", Revision: "private-revision"}, UpdatedAt: at}}
	h.ledger = []proto.AssistantEntry{
		{ID: "main-rule", Type: proto.AssistantEntryTypeRule, Text: "Main rule", Status: proto.AssistantEntryStatusActive, At: at,
			Source: proto.AssistantEntrySource{Machine: "computer", Session: "main-conversation", Message: "source-message"}, Quote: "The owner said this", Scope: proto.AssistantEntryScope{Project: []string{"alpha"}}},
		{ID: "private-rule", OriginSpace: "private", Type: proto.AssistantEntryTypeRule, Text: "Private rule", Status: proto.AssistantEntryStatusActive, At: at,
			Source: proto.AssistantEntrySource{Machine: "computer", Session: "private-conversation"}, Scope: proto.AssistantEntryScope{Project: []string{"alpha"}}},
		{ID: "managed-rule", Type: proto.AssistantEntryTypeRule, Text: "Managed rule", Status: proto.AssistantEntryStatusActive, At: at,
			Rule: &proto.AssistantEntryRule{Rulebook: "book"}},
		{ID: "old-rule", Type: proto.AssistantEntryTypeRule, Text: "Old rule", Status: proto.AssistantEntryStatusSuperseded, At: at},
	}
	for _, slug := range []string{"alpha", "beta", "sensitive"} {
		if err := h.engine.AppendProjectMemory(slug, kb.ProjectMemoryRecord{ID: "memory-" + slug, TodoID: "todo-matching", Type: kb.ProjectMemoryOutcome,
			Conclusion: "Project memory " + slug, RecordedAt: at.Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "projects", slug, "agent-notes.md")
		if err := os.WriteFile(path, []byte("# Published "+slug+"\n\nUse this workflow."), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "topics", "shared"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "topics", "shared", "agent-notes.md"), []byte("---\nagent_notes:\n  always: true\n---\n# Global rules\n\nCheck the result."), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterRecordRoutes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }, h)
	return h, mux
}

const recordTestPath = "/api/v1/assistant/memory/records"

func TestLegacyMemoryListPreservesSpaceAndCards(t *testing.T) {
	const body = `{"files":[{"name":"note.md"}]}`
	var calls []map[string]any
	mux := http.NewServeMux()
	RegisterRecordRoutes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) }, RecordBindings{
		CallMemory: func(_ context.Context, op map[string]any, out any) error {
			calls = append(calls, op)
			return json.Unmarshal([]byte(body), out)
		},
	})
	for _, path := range []string{"/api/v1/assistant/memory", "/api/v1/assistant/memory?space=private&view=cards"} {
		w := callRecord(mux, http.MethodGet, path, "", "full")
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != body {
			t.Fatalf("legacy list %s: %d %s", path, w.Code, w.Body)
		}
	}
	if len(calls) != 2 || calls[0]["op"] != "list" || calls[0]["space"] != "" || calls[0]["cards"] != nil ||
		calls[1]["op"] != "list" || calls[1]["space"] != "private" || calls[1]["cards"] != true {
		t.Fatalf("legacy operations: %v", calls)
	}
}

func callRecord(mux *http.ServeMux, method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(wire.RoleHeader, role)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func readRecordPage(t *testing.T, mux *http.ServeMux, query string) wire.MemoryRecords {
	t.Helper()
	w := callRecord(mux, http.MethodGet, recordTestPath+query, "", "full")
	var out wire.MemoryRecords
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("record response can be cached")
	}
	return out
}

func recordByTitle(t *testing.T, page wire.MemoryRecords, title string) wire.MemoryRecord {
	t.Helper()
	for _, r := range page.Records {
		if r.Title == title {
			return r
		}
	}
	t.Fatalf("missing record %q", title)
	return wire.MemoryRecord{}
}

func TestMemoryRecordsProjectionPrivacyAndFilters(t *testing.T) {
	h, mux := newRecordFixture(t)
	main := readRecordPage(t, mux, "?status=current")
	for _, row := range main.Records {
		if row.Scope.Space != "" || strings.Contains(row.Text, "Private") || strings.Contains(row.Text, "sensitive") {
			t.Fatalf("main space exposed a different partition: %+v", row)
		}
		if row.Status == wire.MemoryRecordSuperseded {
			t.Fatal("current filter included replaced entry")
		}
	}
	if recordByTitle(t, main, "Published alpha").Kind != wire.MemoryRecordRule ||
		recordByTitle(t, main, "Main note").Actions.Forget != wire.MemoryForgetFile ||
		recordByTitle(t, main, "Global rules").Scope.Kind != wire.MemoryScopeSpace {
		t.Fatal("missing typed source or scope")
	}
	project := readRecordPage(t, mux, "?project=alpha&status=current")
	if len(project.Records) != 3 {
		t.Fatalf("project projection must contain its rule, note and memory: %+v", project.Records)
	}
	for _, row := range project.Records {
		if !slices.ContainsFunc(row.Scope.Projects, func(ref wire.MemoryRecordRef) bool { return ref.ID == "alpha" }) {
			t.Fatalf("unrelated row: %+v", row)
		}
	}
	rules := readRecordPage(t, mux, "?project=alpha&kind=rule&q=workflow")
	if len(rules.Records) != 1 || rules.Records[0].Title != "Published alpha" {
		t.Fatalf("server filters: %+v", rules)
	}
	knowledgeReads := h.knowledgeReads
	private := readRecordPage(t, mux, "?space=private")
	if len(private.Records) != 2 || h.knowledgeReads != knowledgeReads {
		t.Fatalf("private space opened shared KB or leaked rows: %+v", private)
	}
	privateFile := recordByTitle(t, private, "Private note")
	if privateFile.ID == recordByTitle(t, main, "Main note").ID {
		t.Fatal("identical filenames in two spaces have the same identity")
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		w := callRecord(mux, method, recordTestPath+"/"+string(privateFile.ID), `{"revision":"private-revision"}`, "full")
		if w.Code != 404 {
			t.Fatalf("cross-space %s: %d %s", method, w.Code, w.Body)
		}
	}
	reads := h.memoryReads + h.ledgerReads + h.knowledgeReads
	for _, role := range []string{"answer", "extension"} {
		if w := callRecord(mux, http.MethodGet, recordTestPath, "", role); w.Code != 403 {
			t.Fatalf("%s read: %d", role, w.Code)
		}
	}
	if w := callRecord(mux, http.MethodGet, recordTestPath+"?space=unregistered", "", "full"); w.Code != 404 {
		t.Fatalf("unknown space: %d", w.Code)
	}
	if h.memoryReads+h.ledgerReads+h.knowledgeReads != reads {
		t.Fatal("denied requests reached a source")
	}
}

func TestMemoryRecordsHideLedgerWithUnverifiedSourceSpace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		space   string
		machine string
		session string
	}{
		{"moved into a private space", "", "computer", "private-conversation"},
		{"recorded in another private space", "private", "computer", "main-conversation"},
		{"same session id on another computer", "", "another-computer", "main-conversation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mux := newRecordFixture(t)
			entry := proto.AssistantEntry{ID: "unverified-rule", OriginSpace: tc.space,
				Type: proto.AssistantEntryTypeRule, Text: "Unverified record", Quote: "Unverified source text",
				Status: proto.AssistantEntryStatusActive,
				Source: proto.AssistantEntrySource{Machine: tc.machine, Session: tc.session}}
			h.ledger = append(h.ledger, entry)
			key := recordKey{Source: wire.MemorySourceLedger, Space: tc.space, ID: string(entry.ID)}
			query := "?space=" + url.QueryEscape(tc.space)
			page := readRecordPage(t, mux, query+"&source=ledger")
			if slices.ContainsFunc(page.Records, func(row wire.MemoryRecord) bool { return row.ID == key.encode() }) {
				t.Fatal("list exposed a record whose source space was not verified")
			}
			path := recordTestPath + "/" + string(key.encode())
			if w := callRecord(mux, http.MethodGet, path+query, "", "full"); w.Code != http.StatusNotFound {
				t.Fatalf("detail status = %d, want 404", w.Code)
			}
			if w := callRecord(mux, http.MethodPost, path+"/correct"+query, `{"revision":"unverified-rule"}`, "full"); w.Code != http.StatusNotFound || len(h.writes) != 0 {
				t.Fatalf("correction status = %d, writes = %v, want 404 and no writes", w.Code, h.writes)
			}
		})
	}
}

func TestMemoryRecordsCorrectionAndForget(t *testing.T) {
	h, mux := newRecordFixture(t)
	page := readRecordPage(t, mux, "?status=current")
	file := recordByTitle(t, page, "Main note")
	path := recordTestPath + "/" + string(file.ID)
	if w := callRecord(mux, http.MethodPost, path+"/correct", `{"revision":"wrong-revision","text":"Edited"}`, "full"); w.Code != 409 || len(h.writes) != 0 {
		t.Fatalf("stale correction: %d %+v", w.Code, h.writes)
	}
	if w := callRecord(mux, http.MethodPost, path+"/correct", `{"revision":"main-revision","text":"Edited"}`, "full"); w.Code != 200 {
		t.Fatalf("correction: %d %s", w.Code, w.Body)
	}
	var detail wire.MemoryRecord
	w := callRecord(mux, http.MethodGet, path, "", "full")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil || detail.Text != "Edited" || detail.Revision != "new-revision" {
		t.Fatalf("read after correction: %d %s", w.Code, w.Body)
	}
	if w := callRecord(mux, http.MethodDelete, path, `{"revision":"main-revision"}`, "full"); w.Code != 409 {
		t.Fatalf("stale forget: %d", w.Code)
	}
	if w := callRecord(mux, http.MethodDelete, path, `{"revision":"new-revision"}`, "full"); w.Code != 200 {
		t.Fatalf("forget: %d %s", w.Code, w.Body)
	}
	if w := callRecord(mux, http.MethodGet, path, "", "full"); w.Code != 404 {
		t.Fatalf("deleted note: %d", w.Code)
	}
	if len(h.files["private"]) != 1 || h.files["private"][0].Card.Body != "Private memory" {
		t.Fatal("changed another space")
	}
	rule := recordByTitle(t, page, "Main rule")
	path = recordTestPath + "/" + string(rule.ID)
	w = callRecord(mux, http.MethodGet, path, "", "full")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil || detail.Source.Session != "main-conversation" || detail.Source.Quote == "" {
		t.Fatalf("ledger source: %d %s", w.Code, w.Body)
	}
	if w := callRecord(mux, http.MethodPost, path+"/correct", `{"revision":"main-rule"}`, "full"); w.Code != 200 {
		t.Fatalf("mark wrong: %d %s", w.Code, w.Body)
	}
	wrong := readRecordPage(t, mux, "?status=wrong")
	if len(wrong.Records) != 1 || wrong.Records[0].ID != rule.ID || wrong.Records[0].Actions.Correct != wire.MemoryCorrectNone {
		t.Fatalf("wrong projection: %+v", wrong)
	}
	managed := recordByTitle(t, page, "Managed rule")
	if w := callRecord(mux, http.MethodPost, recordTestPath+"/"+string(managed.ID)+"/correct", `{"revision":"managed-rule"}`, "full"); w.Code != 403 {
		t.Fatalf("managed mutation: %d", w.Code)
	}
	project := recordByTitle(t, page, "Project memory alpha")
	w = callRecord(mux, http.MethodDelete, recordTestPath+"/"+string(project.ID), `{"revision":"memory-alpha"}`, "full")
	if w.Code != 200 || len(h.engine.ProjectMemoryEffective("alpha")) != 0 || len(h.engine.ProjectMemoryEffective("beta")) != 1 {
		t.Fatalf("project retire: %d %s", w.Code, w.Body)
	}
}

func TestMemoryRecordsPaginationAndLegacySources(t *testing.T) {
	h, mux := newRecordFixture(t)
	h.revisionDelete = false
	h.files[""] = append(h.files[""], recordFileFixture{Name: "legacy.md", Content: "---\ntype: feedback\n---\nLegacy note"})
	page := readRecordPage(t, mux, "")
	legacy := recordByTitle(t, page, "legacy")
	if legacy.Kind != wire.MemoryRecordFeedback || legacy.Actions.Correct != wire.MemoryCorrectNone ||
		recordByTitle(t, page, "Main note").Actions.Forget != wire.MemoryForgetNone {
		t.Fatal("older node got an unsupported action")
	}
	h.memoryError = true
	h.engine = nil
	first := readRecordPage(t, mux, "?limit=1&status=current")
	if len(first.Records) != 1 || first.Next == "" ||
		!slices.Contains(first.Unavailable, wire.MemorySourceFile) || !slices.Contains(first.Unavailable, wire.MemorySourceKnowledge) {
		t.Fatalf("partial first page: %+v", first)
	}
	second := readRecordPage(t, mux, "?limit=1&status=current&after="+url.QueryEscape(first.Next))
	if len(second.Records) != 1 || second.Records[0].ID == first.Records[0].ID || second.Next != "" {
		t.Fatalf("second page: %+v", second)
	}
	if w := callRecord(mux, http.MethodGet, recordTestPath+"?space=private&after="+url.QueryEscape(first.Next), "", "full"); w.Code != 400 {
		t.Fatalf("cross-space cursor: %d", w.Code)
	}
}

func TestUnifiedMemoryRecordProjectLessonRoute(t *testing.T) {
	h, mux := newRecordFixture(t)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := h.engine.UpdateProjectLessons("alpha", func(kb.ProjectLessons) ([]kb.ProjectMemoryRecord, error) {
		return []kb.ProjectMemoryRecord{{ID: "lesson-view", Type: kb.ProjectMemoryLesson, Kind: kb.LessonMissingContext,
			Conclusion: "Confirm the account.", RecordedAt: at, LastSeenAt: at, Verification: kb.ProjectMemoryAccepted}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	page := readRecordPage(t, mux, "?project=alpha&source=project_lesson")
	row := recordByTitle(t, page, "Confirm the account.")
	path := recordTestPath + "/" + string(row.ID)
	w := callRecord(mux, http.MethodPost, path+"/correct", `{"revision":"lesson-view","text":"Confirm the account before starting."}`, "full")
	if w.Code != http.StatusOK {
		t.Fatalf("correction: %d %s", w.Code, w.Body)
	}
	live := h.engine.ProjectLessons("alpha").Live
	if len(live) != 1 || live[0].Conclusion != "Confirm the account before starting." || live[0].SupersedesID != "lesson-view" {
		t.Fatalf("legacy lesson reader: %+v", live)
	}
	w = callRecord(mux, http.MethodPost, path+"/correct", `{"revision":"lesson-view","text":"Stale edit"}`, "full")
	if w.Code != http.StatusNotFound {
		t.Fatalf("stale record got %d", w.Code)
	}
	row = recordByTitle(t, readRecordPage(t, mux, "?project=alpha&source=project_lesson"), "Confirm the account before starting.")
	body, _ := json.Marshal(wire.MemoryRecordChange{Revision: row.Revision})
	w = callRecord(mux, http.MethodDelete, recordTestPath+"/"+string(row.ID), string(body), "full")
	if w.Code != 200 || len(h.engine.ProjectLessons("alpha").Live) != 0 || len(h.engine.ProjectLessons("alpha").Retired) != 1 {
		t.Fatalf("forget lesson: %d %s", w.Code, w.Body)
	}
}
