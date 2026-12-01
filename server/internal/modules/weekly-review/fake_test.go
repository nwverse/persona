package weeklyreview

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// fakePort is the core as the module sees it, in memory.
type fakePort struct {
	mu          sync.Mutex
	loc         *time.Location
	lang        string
	setting     json.RawMessage
	rows        map[string]json.RawMessage
	todos       []modapi.WeeklyReviewTodo
	todosErr    error
	messages    []time.Time
	messagesErr error
	loadErr     error
	// The digests' reading: what each source holds (each call gives the window's), the calls, and the model's
	// answers by system prompt kind ("digest", "narrative").
	words      []modapi.WeeklyReviewWords
	agents     []modapi.WeeklyReviewAgentLine
	chats      []modapi.WeeklyReviewChatDay
	lines      []modapi.WeeklyReviewLogLine
	meetings   []modapi.WeeklyReviewMeeting
	readErr    error
	reads      int
	answers    map[string]string
	answerErr  error
	summarized []asked
}

// asked is one call of the model.
type asked struct{ kind, system, user string }

func newFakePort(t *testing.T) *fakePort {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return &fakePort{loc: loc, lang: "en", rows: map[string]json.RawMessage{}}
}

func (p *fakePort) Location(context.Context) *time.Location { return p.loc }
func (p *fakePort) Lang(context.Context) string             { return p.lang }

func (p *fakePort) Setting(context.Context) json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setting
}

func (p *fakePort) PutSetting(_ context.Context, raw json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setting = raw
	return nil
}

func (p *fakePort) Load(_ context.Context, key string) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loadErr != nil {
		return nil, p.loadErr
	}
	return p.rows[key], nil
}

func (p *fakePort) Save(_ context.Context, key string, raw json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows[key] = append(json.RawMessage(nil), raw...)
	return nil
}

func (p *fakePort) Todos(context.Context) ([]modapi.WeeklyReviewTodo, error) {
	return slices.Clone(p.todos), p.todosErr
}

func (p *fakePort) OwnerMessages(_ context.Context, from, to time.Time) ([]time.Time, error) {
	var out []time.Time
	for _, m := range p.messages {
		if !m.Before(from) && m.Before(to) {
			out = append(out, m)
		}
	}
	return out, p.messagesErr
}

// fakeHost takes what the module registers.
type fakeHost struct {
	info     modapi.Info
	port     modapi.WeeklyReviewPort
	settings []modapi.Setting
	routes   map[string]http.HandlerFunc
	jobs     []string
}

func (h *fakeHost) Logf(string, ...any)                         {}
func (h *fakeHost) AddSetting(s modapi.Setting) error           { h.settings = append(h.settings, s); return nil }
func (h *fakeHost) AddScheduleFacts(modapi.ScheduleFacts) error { return nil }
func (h *fakeHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	if h.routes == nil {
		h.routes = map[string]http.HandlerFunc{}
	}
	h.routes[pattern] = handler
	return nil
}
func (h *fakeHost) AddMCPTool(modapi.MCPTool) error { return nil }
func (h *fakeHost) AddBackgroundJob(name string, _ func(context.Context) error) error {
	h.jobs = append(h.jobs, name)
	return nil
}
func (h *fakeHost) Tasks() modapi.TaskPort                { return nil }
func (h *fakeHost) Todos() modapi.TodoPort                { return nil }
func (h *fakeHost) Inbox() modapi.InboxPort               { return nil }
func (h *fakeHost) Later() modapi.LaterPort               { return nil }
func (h *fakeHost) Schedule() modapi.SchedulePort         { return nil }
func (h *fakeHost) Feed() modapi.FeedPort                 { return nil }
func (h *fakeHost) Delivery() modapi.DeliveryPort         { return nil }
func (h *fakeHost) DayRecap() modapi.DayRecapPort         { return nil }
func (h *fakeHost) Prompts() modapi.PromptPort            { return nil }
func (h *fakeHost) WeeklyReview() modapi.WeeklyReviewPort { return h.port }

func (p *fakePort) read() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return p.readErr
}

// within keeps the items whose moment falls in [from, to), as the core's reading does.
func within[T any](items []T, at func(T) time.Time, from, to time.Time) []T {
	var out []T
	for _, it := range items {
		if t := at(it); !t.Before(from) && t.Before(to) {
			out = append(out, it)
		}
	}
	return out
}

func (p *fakePort) OwnerWords(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewWords, error) {
	return within(p.words, func(w modapi.WeeklyReviewWords) time.Time { return w.At }, from, to), p.read()
}

func (p *fakePort) AgentLines(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewAgentLine, error) {
	return within(p.agents, func(a modapi.WeeklyReviewAgentLine) time.Time { return a.At }, from, to), p.read()
}

func (p *fakePort) ChatDays(_ context.Context, from, _ time.Time, _ int) ([]modapi.WeeklyReviewChatDay, error) {
	return slices.DeleteFunc(slices.Clone(p.chats), func(c modapi.WeeklyReviewChatDay) bool {
		return c.Date != from.Format(time.DateOnly)
	}), p.read()
}

func (p *fakePort) ProjectLines(_ context.Context, from, _ time.Time, _ int) ([]modapi.WeeklyReviewLogLine, error) {
	return slices.DeleteFunc(slices.Clone(p.lines), func(l modapi.WeeklyReviewLogLine) bool {
		return !strings.HasPrefix(l.Line, "- "+from.Format(time.DateOnly))
	}), p.read()
}

func (p *fakePort) Meetings(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewMeeting, error) {
	return within(p.meetings, func(m modapi.WeeklyReviewMeeting) time.Time { return m.At }, from, to), p.read()
}

// asked are the model's calls of one kind.
func (p *fakePort) asked(kind string) []asked {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []asked
	for _, a := range p.summarized {
		if a.kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// Summarize answers by the prompt asked: the narrative's mentions "highlights", a digest's does not.
func (p *fakePort) Summarize(_ context.Context, system, user string, _ int) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kind := "digest"
	if strings.Contains(system, `"highlights"`) {
		kind = "narrative"
	}
	p.summarized = append(p.summarized, asked{kind: kind, system: system, user: user})
	if p.answerErr != nil {
		return "", p.answerErr
	}
	return p.answers[kind], nil
}
