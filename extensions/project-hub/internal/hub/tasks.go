package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tasksPath         = "/api/v1/tasks"
	personalItemsPath = "/api/v1/modules/personal-todos/items"
	personalItemsRel  = "modules/personal-todos/items"
)

// errOwnerRowsNotHonored marks a task-list answer from a peer that ignored include=owner_rows.
var errOwnerRowsNotHonored = errors.New("任务列表未确认 owner_rows 能力")

func errorFields(body []byte) (code, message string) {
	var e struct {
		Code    string `json:"code"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &e); err != nil {
		return "", ""
	}
	return e.Code, firstNonEmpty(e.Message, e.Error)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func newOpID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("project-hub-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (c *Client) todoPrefix() string {
	if c.generation() == genLegacy {
		return "todos"
	}
	return "tasks"
}

// routeGenerationAbsent reports whether the hub lacks the planning task list contract. Only a
// pre-handler absent route or the exact 400 invalid_task_include rejection permits the legacy read;
// a present route with incomplete planning data is a hard error and must not be masked by fallback.
func routeGenerationAbsent(err error) bool {
	if ext.IsExtensionRouteAbsent(err) {
		return true
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) && he.StatusCode == http.StatusBadRequest && he.Code == "invalid_task_include" {
		return true
	}
	return false
}

// errPlanningIncomplete is returned when a planning row misses a required object or field.
var errPlanningIncomplete = errors.New("任务规划字段不完整")

type taskPage struct {
	Tasks      []json.RawMessage `json:"tasks"`
	NextCursor string            `json:"next_cursor"`
}

// mergePersonal appends personal-only rows after the authoritative task rows, deduplicating by ID.
func (s *TodoSnapshot) mergePersonal(raw []json.RawMessage) {
	for _, item := range raw {
		var t ext.Todo
		if err := json.Unmarshal(item, &t); err != nil || t.ID == "" {
			continue
		}
		if _, ok := s.Domains[t.ID]; ok {
			continue
		}
		s.Todos = append(s.Todos, t)
		s.Domains[t.ID] = DomainPersonal
	}
}

// planningWire is the required "planning" object of GET /api/v1/tasks?include=owner_rows,planning.
// Required members are pointers so an explicit false/[] is distinguishable from a missing key.
type planningWire struct {
	Notes                *string            `json:"notes"`
	After                *[]string          `json:"after"`
	Agents               *[]planningAgent   `json:"agents"`
	PrerequisiteBlockers *[]string          `json:"prerequisite_blockers"`
	RequireAcceptedAfter *bool              `json:"require_accepted_after"`
	DependenciesComplete *bool              `json:"dependencies_complete"`
	StartError           string             `json:"start_error,omitempty"`
	Stage                string             `json:"stage,omitempty"`
	StageKind            string             `json:"stage_kind,omitempty"`
	PRURL                string             `json:"pr_url,omitempty"`
	DueDate              string             `json:"due_date,omitempty"`
	Thread               *planningThread    `json:"thread,omitempty"`
	Lineage              *[]planningLineage `json:"lineage,omitempty"`
}

type planningAgent struct {
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	Title       string     `json:"title,omitempty"`
	Cwd         string     `json:"cwd,omitempty"`
	LinkedAt    time.Time  `json:"linked_at,omitempty"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`
	StartError  string     `json:"start_error,omitempty"`
}

type planningThread struct {
	Channel string `json:"channel,omitempty"`
	ChatID  string `json:"chat_id,omitempty"`
}

type planningLineage struct {
	TodoID       string `json:"todo_id"`
	Continues    string `json:"continues,omitempty"`
	SupersededBy string `json:"superseded_by,omitempty"`
}

func (p planningWire) validate() error {
	if p.Notes == nil || p.After == nil || p.Agents == nil ||
		p.PrerequisiteBlockers == nil || p.RequireAcceptedAfter == nil || p.DependenciesComplete == nil {
		return errPlanningIncomplete
	}
	return nil
}

func (p planningWire) apply(t *ext.Todo, causal *TodoCausal) {
	t.Notes = *p.Notes
	t.After = append([]string(nil), *p.After...)
	t.PrerequisiteBlockers = append([]string(nil), *p.PrerequisiteBlockers...)
	t.RequireAcceptedAfter = *p.RequireAcceptedAfter
	t.StartError = p.StartError
	t.Stage = p.Stage
	t.StageKind = p.StageKind
	t.PRURL = p.PRURL
	t.DueDate = p.DueDate
	agents := make([]ext.TodoAgent, 0, len(*p.Agents))
	for _, a := range *p.Agents {
		agents = append(agents, ext.TodoAgent{
			MachineID:   a.MachineID,
			SessionID:   a.SessionID,
			Title:       a.Title,
			Cwd:         a.Cwd,
			LinkedAt:    a.LinkedAt,
			ReleasedAt:  a.ReleasedAt,
			DismissedAt: a.DismissedAt,
			StartError:  a.StartError,
		})
	}
	t.Agents = agents
	if p.Thread != nil {
		t.Thread = &wire.TodoEventThread{Channel: p.Thread.Channel, ChatID: p.Thread.ChatID}
	}
	if p.Lineage != nil {
		steps := make([]TodoLineageStep, 0, len(*p.Lineage))
		for _, l := range *p.Lineage {
			steps = append(steps, TodoLineageStep{TodoID: l.TodoID, Continues: l.Continues, SupersededBy: l.SupersededBy})
		}
		causal.Lineage = steps
	}
}

func (c *Client) snapshotTasks(ctx context.Context) (TodoSnapshot, error) {
	s := TodoSnapshot{
		Causal:               map[string]TodoCausal{},
		Domains:              map[string]Domain{},
		Managers:             map[string]string{},
		DependenciesComplete: map[string]bool{},
	}
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 50; page++ {
		q := url.Values{}
		q.Set("include", ext.TaskIncludeOwnerRows+",planning")
		q.Set("limit", "200")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out taskPage
		res, err := c.getJSON(ctx, http.MethodGet, tasksPath+"?"+q.Encode(), nil, &out)
		if err != nil {
			return TodoSnapshot{}, err
		}
		if res.Header.Get(ext.TaskOwnerRowsHeader) != "1" {
			return TodoSnapshot{}, fmt.Errorf("%w: %v", ErrTodoIncomplete, errOwnerRowsNotHonored)
		}
		for _, raw := range out.Tasks {
			var row struct {
				ext.Todo
				Manager  string        `json:"manager"`
				Planning *planningWire `json:"planning"`
			}
			if err := json.Unmarshal(raw, &row); err != nil || row.ID == "" || row.Planning == nil {
				return TodoSnapshot{}, fmt.Errorf("%w: %v", ErrTodoIncomplete, errPlanningIncomplete)
			}
			if err := row.Planning.validate(); err != nil {
				return TodoSnapshot{}, fmt.Errorf("%w: %v", ErrTodoIncomplete, err)
			}
			key := row.Manager + "\x00" + row.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			t := row.Todo
			causal := TodoCausal{}
			row.Planning.apply(&t, &causal)
			if len(causal.Lineage) > 0 {
				s.Causal[t.ID] = causal
			}
			s.Todos = append(s.Todos, t)
			s.Domains[t.ID] = DomainTask
			s.Managers[t.ID] = row.Manager
			s.DependenciesComplete[t.ID] = *row.Planning.DependenciesComplete
		}
		if out.NextCursor == "" {
			items, perr := c.listPersonalItems(ctx)
			if perr != nil {
				// The personal module is optional and absent when off: Core Tasks already carry
				// those rows in that configuration, so the task set stands.
				if !ext.IsExtensionRouteAbsent(perr) {
					return TodoSnapshot{}, perr
				}
			} else {
				s.mergePersonal(items)
			}
			return s, nil
		}
		if cursor == out.NextCursor {
			return TodoSnapshot{}, ErrTodoCursor
		}
		cursor = out.NextCursor
	}
	return TodoSnapshot{}, ErrTodoPages
}

func (c *Client) listPersonalItems(ctx context.Context) ([]json.RawMessage, error) {
	var out struct {
		Items []json.RawMessage `json:"items"`
	}
	if _, err := c.getJSON(ctx, http.MethodGet, personalItemsPath, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// getJSON performs a read and returns the response so callers can inspect headers.
func (c *Client) getJSON(ctx context.Context, method, path string, query url.Values, out any) (*http.Response, error) {
	if query == nil {
		query = url.Values{}
	}
	if enc := query.Encode(); enc != "" {
		if strings.Contains(path, "?") {
			path += "&" + enc
		} else {
			path += "?" + enc
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	r.Header = ext.HubHeaders(c.token)
	r.Header.Set("Accept", "application/json")
	res, err := c.http.Do(r)
	if err != nil {
		return nil, errors.New("会话请求失败，请核对原生记录")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		body, _ := readAllLimited(res.Body)
		code, message := errorFields(body)
		return res, &ext.HubHTTPError{Method: method, Path: path, StatusCode: res.StatusCode, Code: code, Message: message, Body: bytes.TrimSpace(body)}
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			return res, err
		}
	}
	return res, nil
}

func readAllLimited(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, 16<<20))
}

// Revision reads the current optimistic-concurrency revision of one row immediately before a
// dependency mutation. Both task and legacy detail envelopes carry state_revision when supported.
func (c *Client) Revision(ctx context.Context, id string) (int64, error) {
	escaped, err := Path(id)
	if err != nil {
		return 0, err
	}
	if c.generation() == genLegacy {
		var env struct {
			Todo struct {
				StateRevision int64 `json:"state_revision"`
			} `json:"todo"`
		}
		if err := c.request(ctx, http.MethodGet, "todos/"+escaped, nil, &env); err != nil {
			return 0, err
		}
		return env.Todo.StateRevision, nil
	}
	var env struct {
		Task struct {
			StateRevision int64 `json:"state_revision"`
		} `json:"task"`
	}
	if err := c.request(ctx, http.MethodGet, "tasks/"+escaped, nil, &env); err != nil {
		return 0, err
	}
	return env.Task.StateRevision, nil
}

// GetTodo reads one row from the domain it belongs to. The task route is tried first; a business
// 404 probes the personal module. Only a pre-handler absent task route retries the legacy ledger.
func (c *Client) GetTodo(ctx context.Context, id string) (ext.TodoDetail, error) {
	if c.generation() == genLegacy {
		return c.HubHTTPClient.GetTodo(ctx, id)
	}
	escaped, err := Path(id)
	if err != nil {
		return ext.TodoDetail{}, err
	}
	var taskEnv struct {
		Task        json.RawMessage `json:"task"`
		Rounds      json.RawMessage `json:"rounds"`
		RoundsTotal *int            `json:"rounds_total"`
		Recap       json.RawMessage `json:"recap"`
		Results     json.RawMessage `json:"results"`
	}
	_, err = c.getJSON(ctx, http.MethodGet, tasksPath+"/"+escaped, nil, &taskEnv)
	if err == nil {
		return todoDetailFromRaw(taskEnv)
	}
	if ext.IsExtensionRouteAbsent(err) {
		return c.HubHTTPClient.GetTodo(ctx, id)
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) && he.StatusCode == http.StatusNotFound {
		return c.getPersonalTodo(ctx, escaped)
	}
	return ext.TodoDetail{}, err
}

func todoDetailFromRaw(env struct {
	Task        json.RawMessage `json:"task"`
	Rounds      json.RawMessage `json:"rounds"`
	RoundsTotal *int            `json:"rounds_total"`
	Recap       json.RawMessage `json:"recap"`
	Results     json.RawMessage `json:"results"`
}) (ext.TodoDetail, error) {
	var t ext.Todo
	if len(env.Task) == 0 || json.Unmarshal(env.Task, &t) != nil || t.ID == "" {
		return ext.TodoDetail{}, errors.New("Hub 未返回有效任务详情")
	}
	return ext.TodoDetail{Todo: t, Rounds: env.Rounds, RoundsTotal: env.RoundsTotal, Recap: env.Recap, Results: env.Results}, nil
}

func (c *Client) getPersonalTodo(ctx context.Context, escaped string) (ext.TodoDetail, error) {
	// Extensions may read the collection but not GET /items/{id}; resolve through the list.
	items, err := c.listPersonalItems(ctx)
	if err != nil {
		return ext.TodoDetail{}, err
	}
	id, err := url.PathUnescape(escaped)
	if err != nil {
		return ext.TodoDetail{}, err
	}
	for _, raw := range items {
		var t ext.Todo
		if json.Unmarshal(raw, &t) != nil || t.ID == "" {
			continue
		}
		if t.ID == id {
			return ext.TodoDetail{Todo: t}, nil
		}
	}
	return ext.TodoDetail{}, &ext.HubHTTPError{StatusCode: http.StatusNotFound, Path: personalItemsPath + "/" + escaped}
}

func (c *Client) CreateTodo(ctx context.Context, req ext.CreateTodoRequest) (ext.Todo, error) {
	if c.generation() == genLegacy {
		return c.HubHTTPClient.CreateTodo(ctx, req)
	}
	opID := newOpID()
	var env struct {
		Task json.RawMessage `json:"task"`
	}
	body := taskCreateBody(req)
	err := c.requestOp(ctx, http.MethodPost, "tasks", body, &env, opID)
	if err != nil && ext.IsExtensionRouteAbsent(err) {
		var legacyEnv struct {
			Todo ext.Todo `json:"todo"`
		}
		err = c.requestOp(ctx, http.MethodPost, "todos", req, &legacyEnv, opID)
		if err != nil {
			return ext.Todo{}, err
		}
		return legacyEnv.Todo, nil
	}
	if err != nil {
		return ext.Todo{}, err
	}
	var t ext.Todo
	if err := json.Unmarshal(env.Task, &t); err != nil || t.ID == "" {
		return ext.Todo{}, errors.New("Hub 未返回有效任务回执")
	}
	return t, nil
}

func taskCreateBody(req ext.CreateTodoRequest) ext.CreateTaskRequest {
	return ext.CreateTaskRequest{
		Title:       req.Title,
		Notes:       req.Notes,
		Project:     req.Project,
		Kind:        req.Kind,
		DueAt:       req.DueAt,
		Priority:    req.Priority,
		Audience:    req.Audience,
		DirectionID: req.DirectionID,
		Responsible: req.Responsible,
	}
}

// UpdateTodo patches one row. expectedVersion is sent as expected_version for dependency
// edits after the caller re-read the row. The returned receipt is intentionally narrow; callers
// must merge only fields they changed rather than replacing the whole planning projection.
func (c *Client) UpdateTodo(ctx context.Context, id string, domain Domain, req ext.UpdateTodoRequest, expectedVersion *int64) (ext.Todo, error) {
	escaped, err := Path(id)
	if err != nil {
		return ext.Todo{}, err
	}
	if domain == DomainPersonal && c.generation() != genLegacy {
		return c.updatePersonalTodo(ctx, escaped, req)
	}
	opID := newOpID()
	var env struct {
		Task json.RawMessage `json:"task"`
	}
	if c.generation() == genLegacy {
		body := updateTodoMap(req, expectedVersion)
		var legacyEnv struct {
			Todo ext.Todo `json:"todo"`
		}
		err = c.requestOp(ctx, http.MethodPatch, "todos/"+escaped, body, &legacyEnv, opID)
		if err != nil {
			return ext.Todo{}, err
		}
		return legacyEnv.Todo, nil
	}
	body := taskUpdateBody(req)
	body.ExpectedVersion = expectedVersion
	err = c.requestOp(ctx, http.MethodPatch, "tasks/"+escaped, body, &env, opID)
	if err != nil && ext.IsExtensionRouteAbsent(err) {
		var legacyEnv struct {
			Todo ext.Todo `json:"todo"`
		}
		legacyBody := updateTodoMap(req, expectedVersion)
		err = c.requestOp(ctx, http.MethodPatch, "todos/"+escaped, legacyBody, &legacyEnv, opID)
		if err != nil {
			return ext.Todo{}, err
		}
		return legacyEnv.Todo, nil
	}
	if err != nil {
		return ext.Todo{}, err
	}
	var t ext.Todo
	if err := json.Unmarshal(env.Task, &t); err != nil || t.ID == "" {
		return ext.Todo{}, errors.New("Hub 未返回有效任务回执")
	}
	return t, nil
}

// updateTodoMap serializes the wide legacy request and adds the CAS revision for old servers.
func updateTodoMap(req ext.UpdateTodoRequest, expectedVersion *int64) map[string]any {
	raw, _ := json.Marshal(req)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		body = map[string]any{}
	}
	if expectedVersion != nil {
		body["expected_version"] = *expectedVersion
	}
	return body
}

func taskUpdateBody(req ext.UpdateTodoRequest) ext.UpdateTaskRequest {
	return ext.UpdateTaskRequest{
		Title:       req.Title,
		Notes:       req.Notes,
		Done:        req.Done,
		Project:     req.Project,
		PartOf:      req.PartOf,
		After:       req.After,
		DueAt:       req.DueAt,
		Priority:    req.Priority,
		Audience:    req.Audience,
		DirectionID: req.DirectionID,
		ItemType:    req.ItemType,
		Responsible: req.Responsible,
	}
}

func (c *Client) updatePersonalTodo(ctx context.Context, escaped string, req ext.UpdateTodoRequest) (ext.Todo, error) {
	body := ext.UpdatePersonalTodoItemRequest{
		Title:    req.Title,
		Notes:    req.Notes,
		Done:     req.Done,
		DueAt:    req.DueAt,
		DueDate:  req.DueDate,
		Priority: req.Priority,
	}
	var env struct {
		Item json.RawMessage `json:"item"`
	}
	if err := c.request(ctx, http.MethodPatch, personalItemsRel+"/"+escaped, body, &env); err != nil {
		return ext.Todo{}, err
	}
	var t ext.Todo
	if err := json.Unmarshal(env.Item, &t); err != nil || t.ID == "" {
		return ext.Todo{}, errors.New("Hub 未返回有效个人待办回执")
	}
	return t, nil
}
