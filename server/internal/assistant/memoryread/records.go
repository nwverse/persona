package memoryread

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RecordsHost binds the owner view to the existing manager-owned stores and
// mutation paths. None of these operations is available to an extension
// through the unified view.
type RecordsHost interface {
	Spaces(context.Context) []wire.MemoryRecordRef
	Memory(context.Context, map[string]any, any) error
	ListMemoryRecords(context.Context, proto.AssistantEntriesParams, string, string) (proto.AssistantEntriesResult, error)
	Knowledge(context.Context) (*kb.Engine, error)
	KnowledgeDir() string
	KnowledgeWritable(context.Context) bool
	SourceConversationSpaces(context.Context, [][2]string) (map[[2]string]string, error)
	ConversationInSpace(context.Context, string, string, string) bool
	VisibleTodos(context.Context, []string) []wireids.TodoID
	EditMemory(context.Context, string, string, wire.MemoryEdit) (json.RawMessage, error)
	ForgetMemory(context.Context, string, string, string) error
	MarkMemoryRecordWrong(context.Context, string, string) error
	ChangeLesson(*kb.Engine, string, string, string, bool) error
}

type recordView struct{ RecordsHost }

type recordKey struct {
	Source    wire.MemoryRecordSourceKind `json:"source"`
	Space     string                      `json:"space"`
	Container string                      `json:"container,omitempty"`
	ID        string                      `json:"id"`
}

func (k recordKey) encode() wire.MemoryRecordID {
	raw, _ := json.Marshal(k)
	return wire.MemoryRecordID(base64.RawURLEncoding.EncodeToString(raw))
}

func decodeRecordKey(raw string) (recordKey, bool) {
	var k recordKey
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 2048 || json.Unmarshal(b, &k) != nil || k.ID == "" || string(k.encode()) != raw {
		return k, false
	}
	switch k.Source {
	case wire.MemorySourceFile:
		return k, k.Container == "" && k.ID != memoryIndexFile && strings.HasSuffix(k.ID, ".md") && !strings.ContainsAny(k.ID, "/\\\x00")
	case wire.MemorySourceLedger:
		return k, k.Container == ""
	case wire.MemorySourceProjectMemory, wire.MemorySourceProjectLesson:
		return k, k.Space == "" && k.Container != "" && kb.SafeID(k.Container) == k.Container
	case wire.MemorySourceAgentNote:
		return k, k.Space == "" && (k.Container == kb.KindProject || k.Container == kb.KindTopic) && kb.SafeID(k.ID) == k.ID
	}
	return k, false
}

type recordCursor struct {
	At time.Time           `json:"at"`
	ID wire.MemoryRecordID `json:"id"`
}

func (c recordCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

type recordQuery struct {
	space, project, query string
	kind                  wire.MemoryRecordKind
	scope                 wire.MemoryRecordScopeKind
	status                wire.MemoryRecordStatus
	source                wire.MemoryRecordSourceKind
	limit                 int
	after                 recordCursor
	key                   *recordKey
}

func parseRecordQuery(r *http.Request) (recordQuery, error) {
	q := recordQuery{limit: 40}
	for key, values := range r.URL.Query() {
		if len(values) != 1 || len(values[0]) > 4096 {
			return q, errRecordInvalid
		}
		value := values[0]
		switch key {
		case "space":
			q.space = value
		case "project":
			q.project = value
		case "kind":
			q.kind = wire.MemoryRecordKind(value)
		case "scope":
			q.scope = wire.MemoryRecordScopeKind(value)
		case "status":
			q.status = wire.MemoryRecordStatus(value)
		case "source":
			q.source = wire.MemoryRecordSourceKind(value)
		case "q":
			q.query = strings.ToLower(strings.TrimSpace(value))
		case "limit":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 100 {
				return q, errRecordInvalid
			}
			q.limit = n
		case "after":
			raw, err := base64.RawURLEncoding.DecodeString(value)
			if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &q.after) != nil {
				return q, errRecordInvalid
			}
		default:
			return q, errRecordInvalid
		}
	}
	if !validRecordFilters(q) {
		return q, errRecordInvalid
	}
	if r.URL.Query().Has("after") {
		key, ok := decodeRecordKey(string(q.after.ID))
		if !ok || key.Space != q.space {
			return q, errRecordInvalid
		}
	}
	return q, nil
}

func validRecordFilters(q recordQuery) bool {
	if len(q.project) > 256 || len(q.query) > 256 {
		return false
	}
	return (q.kind == "" || recordKind(q.kind) != wire.MemoryRecordUnknown || q.kind == wire.MemoryRecordUnknown) &&
		(q.status == "" || q.status == wire.MemoryRecordCurrent || recordStatus(q.status) != wire.MemoryRecordUnknownStatus || q.status == wire.MemoryRecordUnknownStatus) &&
		(q.scope == "" || slices.Contains([]wire.MemoryRecordScopeKind{wire.MemoryScopeSpace, wire.MemoryScopeProject, wire.MemoryScopeTopic, wire.MemoryScopeLimited}, q.scope)) &&
		(q.source == "" || slices.Contains([]wire.MemoryRecordSourceKind{wire.MemorySourceFile, wire.MemorySourceLedger, wire.MemorySourceProjectMemory, wire.MemorySourceProjectLesson, wire.MemorySourceAgentNote}, q.source))
}

func (q recordQuery) wants(source wire.MemoryRecordSourceKind) bool {
	return (q.source == "" || q.source == source) && (q.key == nil || q.key.Source == source)
}

func (q recordQuery) matches(r wire.MemoryRecord) bool {
	statusMatches := q.status == "" || q.status == r.Status
	if q.status == wire.MemoryRecordCurrent {
		statusMatches = r.Status == wire.MemoryRecordActive || r.Status == wire.MemoryRecordPublished || r.Status == wire.MemoryRecordSaved
	}
	if r.Scope.Space != q.space || q.kind != "" && r.Kind != q.kind || !statusMatches ||
		q.scope != "" && r.Scope.Kind != q.scope || q.project != "" && !slices.ContainsFunc(r.Scope.Projects, func(p wire.MemoryRecordRef) bool { return string(p.ID) == q.project }) {
		return false
	}
	if q.query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Title+"\n"+r.Text+"\n"+r.Description+"\n"+r.Source.Name), q.query)
}

var (
	errRecordInvalid     = i18n.Err("assistant-memory-records.invalid")
	errRecordGone        = i18n.Err("assistant-memory-records.gone")
	errRecordChanged     = i18n.Err("assistant-memory-records.changed")
	errRecordUnavailable = i18n.Err("assistant-memory-records.unavailable")
	errRecordReadOnly    = i18n.Err("assistant-memory-records.read_only")
)

type recordCollection struct {
	records     []wire.MemoryRecord
	projects    map[wire.MemoryRecordRefID]string
	unavailable []wire.MemoryRecordSourceKind
	engine      *kb.Engine
}

func (c *recordCollection) addUnavailable(source wire.MemoryRecordSourceKind) {
	if !slices.Contains(c.unavailable, source) {
		c.unavailable = append(c.unavailable, source)
	}
}

func (c *recordCollection) add(k recordKey, r wire.MemoryRecord) {
	r.ID = k.encode()
	r.Scope.Space = k.Space
	r.Source.Kind = k.Source
	if r.Actions.Correct == "" {
		r.Actions.Correct = wire.MemoryCorrectNone
	}
	if r.Actions.Forget == "" {
		r.Actions.Forget = wire.MemoryForgetNone
	}
	if r.Title == "" {
		first, _, _ := strings.Cut(strings.TrimSpace(r.Text), "\n")
		r.Title = cutUTF8(first, 180)
	}
	c.records = append(c.records, r)
}

func (p recordView) read(ctx context.Context, q recordQuery) (recordCollection, error) {
	c := recordCollection{projects: map[wire.MemoryRecordRefID]string{}}
	if q.project == "" && q.wants(wire.MemorySourceFile) {
		if err := p.readFiles(ctx, q, &c); err != nil {
			c.addUnavailable(wire.MemorySourceFile)
		}
	}
	if q.wants(wire.MemorySourceLedger) {
		if err := p.readLedger(ctx, q, &c); err != nil {
			c.addUnavailable(wire.MemorySourceLedger)
		}
	}
	// The KB publication and project-memory stores are shared by the main
	// assistant. They have no private-space partition. A private-space query
	// must never open them, even when it names a real project.
	if q.space == "" && (q.wants(wire.MemorySourceProjectMemory) || q.wants(wire.MemorySourceProjectLesson) || q.wants(wire.MemorySourceAgentNote)) {
		p.readKnowledge(ctx, q, &c)
	}
	return c, ctx.Err()
}

func recordSpaces(p RecordsHost, ctx context.Context, space string) ([]wire.MemoryRecordRef, bool) {
	spaces := p.Spaces(ctx)
	return spaces, slices.ContainsFunc(spaces, func(s wire.MemoryRecordRef) bool { return string(s.ID) == space })
}

func recordOrder(a, b wire.MemoryRecord) int {
	if d := b.UpdatedAt.Compare(a.UpdatedAt); d != 0 {
		return d
	}
	return strings.Compare(string(a.ID), string(b.ID))
}

func (p recordView) list(w http.ResponseWriter, r *http.Request) {
	q, err := parseRecordQuery(r)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	spaces, ok := recordSpaces(p, r.Context(), q.space)
	if !ok {
		writeRecordError(w, errRecordGone)
		return
	}
	c, err := p.read(r.Context(), q)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	out := wire.MemoryRecords{Records: []wire.MemoryRecord{}, Spaces: spaces, Projects: []wire.MemoryRecordRef{}, Unavailable: c.unavailable}
	for _, row := range c.records {
		for _, project := range row.Scope.Projects {
			if _, ok := c.projects[project.ID]; !ok {
				c.projects[project.ID] = project.Name
			}
		}
	}
	for id, name := range c.projects {
		out.Projects = append(out.Projects, wire.MemoryRecordRef{ID: id, Name: name})
	}
	slices.SortFunc(out.Projects, func(a, b wire.MemoryRecordRef) int {
		if cmp := strings.Compare(a.Name, b.Name); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	c.records = slices.DeleteFunc(c.records, func(row wire.MemoryRecord) bool { return !q.matches(row) })
	slices.SortFunc(c.records, recordOrder)
	for _, row := range c.records {
		if q.after.ID != "" && (row.UpdatedAt.After(q.after.At) || row.UpdatedAt.Equal(q.after.At) && row.ID <= q.after.ID) {
			continue
		}
		if len(out.Records) == q.limit {
			last := out.Records[len(out.Records)-1]
			out.Next = (recordCursor{At: last.UpdatedAt, ID: last.ID}).encode()
			break
		}
		row = c.withProjectNames(row)
		row = limitRecordText(row, 900)
		row.Source.Quote, row.Source.Location = "", ""
		row.Source.Machine, row.Source.Session, row.Source.Message, row.Source.TodoIDs = "", "", "", nil
		out.Records = append(out.Records, row)
	}
	apierr.WriteJSON(w, out)
}

func (c recordCollection) withProjectNames(row wire.MemoryRecord) wire.MemoryRecord {
	for i, ref := range row.Scope.Projects {
		if name := c.projects[ref.ID]; name != "" {
			row.Scope.Projects[i].Name = name
		}
	}
	return row
}

func limitRecordText(row wire.MemoryRecord, limit int) wire.MemoryRecord {
	row.Title = cutUTF8(row.Title, 256)
	row.Description = cutUTF8(row.Description, 1024)
	row.Source.Quote = cutUTF8(row.Source.Quote, 16<<10)
	if len(row.Text) > limit {
		row.Text, row.Truncated = cutUTF8(row.Text, limit), true
	}
	return row
}

func (p recordView) resolve(r *http.Request) (wire.MemoryRecord, recordKey, *kb.Engine, error) {
	var row wire.MemoryRecord
	key, ok := decodeRecordKey(r.PathValue("id"))
	if !ok || key.Space != r.URL.Query().Get("space") {
		return row, key, nil, errRecordGone
	}
	if _, ok = recordSpaces(p, r.Context(), key.Space); !ok {
		return row, key, nil, errRecordGone
	}
	c, err := p.read(r.Context(), recordQuery{space: key.Space, key: &key})
	if err != nil {
		return row, key, nil, err
	}
	for _, found := range c.records {
		if found.ID == key.encode() {
			return c.withProjectNames(found), key, c.engine, nil
		}
	}
	if len(c.unavailable) != 0 {
		return row, key, nil, errRecordUnavailable
	}
	return row, key, nil, errRecordGone
}

func (p recordView) detail(w http.ResponseWriter, r *http.Request) {
	row, _, _, err := p.resolve(r)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	row = limitRecordText(row, 128<<10)
	if row.Truncated && row.Actions.Correct == wire.MemoryCorrectEdit {
		row.Actions.Correct = wire.MemoryCorrectNone
	}
	apierr.WriteJSON(w, row)
}

func (p recordView) change(w http.ResponseWriter, r *http.Request, forget bool) {
	var in wire.MemoryRecordChange
	inReader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	inReader.DisallowUnknownFields()
	if err := inReader.Decode(&in); err != nil || in.Revision == "" {
		writeRecordError(w, errRecordInvalid)
		return
	}
	row, key, engine, err := p.resolve(r)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	if in.Revision != row.Revision {
		writeRecordError(w, errRecordChanged)
		return
	}
	err = p.mutate(r.Context(), row, key, engine, in, forget)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	apierr.WriteJSON(w, struct {
		OK bool `json:"ok"`
	}{true})
}

func (p recordView) mutate(ctx context.Context, row wire.MemoryRecord, key recordKey, engine *kb.Engine, in wire.MemoryRecordChange, forget bool) error {
	if forget {
		if in.Text != "" {
			return errRecordInvalid
		}
		switch row.Actions.Forget {
		case wire.MemoryForgetFile:
			return p.ForgetMemory(ctx, key.Space, key.ID, in.Revision)
		case wire.MemoryForgetRetire:
			switch key.Source {
			case wire.MemorySourceProjectMemory:
				_, err := engine.RetireProjectMemory(key.Container, key.ID, "", kb.ProjectMemoryOwner, time.Now())
				return err
			case wire.MemorySourceProjectLesson:
				return p.ChangeLesson(engine, key.Container, key.ID, "", true)
			}
		}
		return errRecordReadOnly
	}
	switch row.Actions.Correct {
	case wire.MemoryCorrectMarkWrong:
		if in.Text != "" {
			return errRecordInvalid
		}
		return p.MarkMemoryRecordWrong(ctx, key.Space, key.ID)
	case wire.MemoryCorrectEdit:
		if strings.TrimSpace(in.Text) == "" || len(row.Text) > 128<<10 ||
			row.Actions.MaxCharacters > 0 && len([]rune(in.Text)) > row.Actions.MaxCharacters {
			return errRecordInvalid
		}
		switch key.Source {
		case wire.MemorySourceFile:
			_, err := p.EditMemory(ctx, key.Space, key.ID, wire.MemoryEdit{Revision: in.Revision, Body: &in.Text})
			return err
		case wire.MemorySourceProjectLesson:
			return p.ChangeLesson(engine, key.Container, key.ID, in.Text, false)
		}
	}
	return errRecordReadOnly
}

func writeRecordError(w http.ResponseWriter, err error) {
	var refusal *rpc.Error
	switch {
	case errors.Is(err, errRecordInvalid):
		apierr.Write(w, http.StatusBadRequest, errRecordInvalid)
	case errors.Is(err, errRecordGone), errors.Is(err, db.ErrEntryNotFound), errors.Is(err, kb.ErrMemoryRecordGone), errors.Is(err, kb.ErrNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "memory_record_gone", errRecordGone)
	case errors.Is(err, errRecordChanged), errors.Is(err, db.ErrEntrySuperseded), errors.Is(err, kb.ErrLessonChanged),
		errors.As(err, &refusal) && refusal.Code == wire.MemoryEditConflict:
		apierr.WriteCode(w, http.StatusConflict, wire.MemoryEditConflict, errRecordChanged)
	case errors.Is(err, errRecordReadOnly), errors.Is(err, kb.ErrReadOnly), errors.Is(err, kb.ErrReferenceOnly):
		apierr.Write(w, http.StatusForbidden, errRecordReadOnly)
	case errors.Is(err, errRecordUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, errRecordUnavailable)
	default:
		apierr.Call(w, err)
	}
}

func (p recordView) legacyList(w http.ResponseWriter, r *http.Request) {
	var res json.RawMessage
	op := map[string]any{"op": "list", "space": r.URL.Query().Get("space")}
	if r.URL.Query().Get("view") == "cards" {
		op["cards"] = true
	}
	if err := p.Memory(r.Context(), op, &res); err != nil {
		apierr.Call(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(res)
}

// RegisterRecordRoutes mounts the memory file API and the versioned owner projection.
func RegisterRecordRoutes(handle func(string, http.HandlerFunc), host RecordsHost) {
	p := recordView{host}
	owner := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !requestrole.Full(r) || r.Header.Get(wire.ExtensionHeader) != "" {
				apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
				return
			}
			fn(w, r)
		}
	}
	handle("GET /api/v1/assistant/memory", p.legacyList)
	handle(wire.RouteMemoryRecords, owner(p.list))
	handle(wire.RouteMemoryRecord, owner(p.detail))
	handle(wire.RouteCorrectMemoryRecord, owner(func(w http.ResponseWriter, r *http.Request) { p.change(w, r, false) }))
	handle(wire.RouteForgetMemoryRecord, owner(func(w http.ResponseWriter, r *http.Request) { p.change(w, r, true) }))
}
