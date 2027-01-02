package codexapptest

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Thread is a Codex thread and its queue, as codex-cli 0.180.0 runs them. When a turn ends by itself, completed or failed,
// the submission that waited longest gets the next one. An interrupted turn stops the queue, for a process that resumes the
// thread later too: an add starts nothing then. It goes on once another turn ends by itself, or from the submission that
// thread/queue/start names.
type Thread struct {
	mu       sync.Mutex
	turn     string
	turns    int
	added    int
	stopped  bool
	waiting  []Submission
	ran      []Ran
	settings map[string]any
}

// Submission is a message that waits in the queue.
type Submission struct {
	ID, Client string
	Input      []map[string]any
}

// Ran is a message that a turn took, with the settings the turn had.
type Ran struct {
	Turn, Words, Approval string
	Input                 []map[string]any
}

// Told is a notification to every client of the thread.
type Told struct {
	Method string
	Params map[string]any
}

// NewThread is a thread with a turn that runs.
func NewThread(turn string) *Thread {
	return &Thread{turn: turn, turns: 1, settings: map[string]any{}}
}

// Words are the text items of an input.
func Words(input []map[string]any) string {
	var words []string
	for _, in := range input {
		if text, _ := in["text"].(string); text != "" {
			words = append(words, text)
		}
	}
	return strings.Join(words, "\n")
}

// Answer is what the app-server answers, and what it tells after that. known is false when the request is not about the
// thread's turns, settings and queue.
func (t *Thread) Answer(method string, params json.RawMessage) (result any, refused *nodekit.CodexError, told []Told, known bool) {
	var all map[string]any
	var p struct {
		Input      []map[string]any `json:"input"`
		Client     string           `json:"clientUserMessageId"`
		Submission string           `json:"queuedSubmissionId"`
		Expected   string           `json:"expectedTurnId"`
	}
	_, _ = json.Unmarshal(params, &all), json.Unmarshal(params, &p)
	invalid := func(why string) (any, *nodekit.CodexError, []Told, bool) {
		return nil, &nodekit.CodexError{Code: -32600, Message: why}, nil, true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	at := slices.IndexFunc(t.waiting, func(s Submission) bool { return s.ID == p.Submission })
	switch method {
	case "thread/queue/list":
		data := []any{}
		for _, s := range t.waiting {
			data = append(data, map[string]any{"id": s.ID, "clientUserMessageId": s.Client, "input": s.Input})
		}
		return map[string]any{"data": data}, nil, nil, true
	case "thread/queue/add":
		t.added++
		s := Submission{ID: fmt.Sprintf("sub-%d", t.added), Client: p.Client, Input: p.Input}
		t.waiting = append(t.waiting, s)
		told = []Told{{"thread/queue/changed", map[string]any{}}}
		if t.turn == "" && !t.stopped {
			told = append(told, t.nextLocked()...)
		}
		return map[string]any{"queuedSubmission": map[string]any{"id": s.ID}}, nil, told, true
	case "thread/queue/delete":
		if at >= 0 {
			t.waiting = slices.Delete(t.waiting, at, at+1)
			told = []Told{{"thread/queue/changed", map[string]any{}}}
		}
		return map[string]any{"deleted": at >= 0}, nil, told, true
	case "thread/queue/start":
		if t.turn != "" {
			return invalid("thread already has an active or pending turn")
		}
		if at < 0 {
			return invalid("queued submission not found: " + p.Submission)
		}
		s := t.waiting[at]
		t.waiting = slices.Delete(t.waiting, at, at+1)
		told = append([]Told{{"thread/queue/changed", map[string]any{}}}, t.beginLocked(s.Input)...)
		return map[string]any{"turn": map[string]any{"id": t.turn, "status": "inProgress"}}, nil, told, true
	case "thread/settings/update", "turn/start":
		for _, other := range []string{"threadId", "input"} {
			delete(all, other)
		}
		maps.Copy(t.settings, all)
		if method != "turn/start" {
			return map[string]any{}, nil, nil, true
		}
		if t.turn == "" {
			told = t.beginLocked(p.Input)
		} else {
			t.takesLocked(p.Input) // the turn that runs takes it
		}
		return map[string]any{"turn": map[string]any{"id": t.turn, "status": "inProgress"}}, nil, told, true
	case "turn/steer":
		if t.turn == "" || t.turn != p.Expected {
			return invalid("no active turn to steer")
		}
		t.takesLocked(p.Input)
		return map[string]any{"turnId": t.turn}, nil, nil, true
	case "turn/interrupt":
		if t.turn == "" {
			return invalid("no active turn to interrupt")
		}
		return map[string]any{}, nil, t.endLocked("interrupted"), true
	case "thread/read":
		status := "completed"
		if t.turn != "" {
			status = "inProgress"
		} else if t.stopped {
			status = "interrupted"
		}
		return map[string]any{"thread": map[string]any{"turns": []any{map[string]any{"id": fmt.Sprintf("turn-%d", t.turns), "status": status}}}}, nil, nil, true
	}
	return nil, nil, nil, false
}

// Ends has the turn end by itself as status says, and is what the app-server tells then.
func (t *Thread) Ends(status string) []Told {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turn == "" {
		return nil
	}
	return t.endLocked(status)
}

func (t *Thread) endLocked(status string) []Told {
	told := []Told{{"turn/completed", map[string]any{"turn": map[string]any{"id": t.turn, "status": status}}}}
	t.turn, t.stopped = "", status == "interrupted"
	if t.stopped {
		return told
	}
	return append(told, t.nextLocked()...)
}

func (t *Thread) nextLocked() []Told {
	if len(t.waiting) == 0 {
		return nil
	}
	s := t.waiting[0]
	t.waiting = slices.Delete(t.waiting, 0, 1)
	return append([]Told{{"thread/queue/changed", map[string]any{}}}, t.beginLocked(s.Input)...)
}

func (t *Thread) beginLocked(input []map[string]any) []Told {
	t.turns++
	t.turn = fmt.Sprintf("turn-%d", t.turns)
	t.takesLocked(input)
	return []Told{{"turn/started", map[string]any{"turn": map[string]any{"id": t.turn, "status": "inProgress"}}}}
}

func (t *Thread) takesLocked(input []map[string]any) {
	approval, _ := t.settings["approvalPolicy"].(string)
	t.ran = append(t.ran, Ran{Turn: t.turn, Words: Words(input), Approval: approval, Input: input})
}

// Took is every message a turn took, in order.
func (t *Thread) Took() []Ran {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.ran)
}

// Waiting is what the queue holds, the next one first.
func (t *Thread) Waiting() []Submission {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.waiting)
}

// Turn is the turn that runs, "" for none.
func (t *Thread) Turn() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.turn
}
