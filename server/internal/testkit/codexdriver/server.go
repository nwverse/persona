package codexdriver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/nodeproto"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// threadCalls is how many thread/* requests the fake app-server got.
func (f *Server) ThreadCalls() int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	calls := 0
	for _, m := range f.Got {
		if strings.HasPrefix(m.Method, "thread/") {
			calls++
		}
	}
	return calls
}

// conns is how many connections the fake app-server is serving now, and how many it accepted in all.
func (f *Server) Conns() (open, accepted int) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Open, f.Accepted
}

type Server struct {
	Mu            sync.Mutex
	Home          string
	Threads       []string
	Got           []agentexec.CodexMessage
	Socket        *websocket.Conn
	Replies       []agentexec.CodexMessage
	Drop          string
	Reject        string
	RejectCode    int    // the error code a rejected call gets; 0: -32600
	RejectMessage string // the error text a rejected call gets; empty: "rejected"
	Hangup        string // a call to it closes the connection instead of an answer
	// slowRead: threads whose thread/read is never answered, as an app-server too slow for it.
	SlowRead      map[string]bool
	ResumeRequest bool
	Ephemeral     string
	// active: thread/read and thread/resume say a turn runs in the threads (status "active"), as while one does.
	Active bool
	// models answers model/list; threadModel / threadEffort are the threads' configured model and effort (codex_effort.go).
	Models                    any
	ThreadModel, ThreadEffort string
	// archive plays thread/archive and thread/unarchive on the home's files (archive_test.go), before any reject.
	Archive interface{ Move(method, thread string) }
	// backgroundReply overrides the versioned inventory fixture's terminal response.
	BackgroundReply map[string]any
	BackgroundPages map[string]map[string]any
	Response        func(string, map[string]any) (any, bool)
	// open: the connections being served now; accepted: every connection served so far. A connection stops counting
	// as open only once all it carried is in got.
	Open, Accepted int
}

func (f *Server) Serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	f.Mu.Lock()
	f.Socket = c
	f.Open++
	f.Accepted++
	f.Mu.Unlock()
	defer func() {
		f.Mu.Lock()
		f.Open--
		f.Mu.Unlock()
	}()
	for {
		_, b, err := c.Read(r.Context())
		if err != nil {
			return
		}
		var m agentexec.CodexMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		f.Mu.Lock()
		f.Got = append(f.Got, m)
		ids := append([]string(nil), f.Threads...)
		drop, reject, code, rejectMessage, ephemeral, hangup := f.Drop, f.Reject, f.RejectCode, f.RejectMessage, f.Ephemeral, f.Hangup
		models, model, effort, archive := f.Models, f.ThreadModel, f.ThreadEffort, f.Archive
		background := f.BackgroundReply
		backgroundPages := f.BackgroundPages
		status := map[string]any{"type": "idle"}
		if f.Active {
			status = map[string]any{"type": "active", "activeFlags": []string{}}
		}
		response := f.Response
		f.Mu.Unlock()
		if code == 0 {
			code = -32600
		}
		if m.Method == "" {
			f.Mu.Lock()
			f.Replies = append(f.Replies, m)
			f.Mu.Unlock()
			continue
		}
		if len(m.ID) == 0 {
			continue
		}
		if m.Method == drop {
			continue
		}
		if m.Method == hangup {
			return
		}
		if archive != nil && (m.Method == "thread/archive" || m.Method == "thread/unarchive") {
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			archive.Move(m.Method, p.ThreadID)
		}
		if m.Method == reject {
			if rejectMessage == "" {
				rejectMessage = "rejected"
			}
			f.PushTo(c, map[string]any{"id": m.ID, "error": map[string]any{"code": code, "message": rejectMessage}})
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(m.Params, &p)
		var result any = map[string]any{}
		thread, _ := p["threadId"].(string)
		d := map[string]any{"id": thread, "name": "合成会话", "cwd": f.Home, "status": status}
		if model != "" {
			d["model"] = model
		}
		if effort != "" {
			d["reasoningEffort"] = effort
		}
		if response != nil {
			if value, handled := response(m.Method, p); handled {
				if rpcErr, ok := value.(interface{ RPCCode() int }); ok {
					f.PushTo(c, map[string]any{"id": m.ID, "error": rpcErr})
				} else {
					f.PushTo(c, map[string]any{"id": m.ID, "result": value})
				}
				continue
			}
		}
		switch m.Method {
		case "thread/queue/add":
			f.PushTo(c, map[string]any{"id": m.ID, "error": &nodeproto.CodexError{Code: -32601, Message: "method not found"}})
			continue
		case "initialize":
			result = map[string]any{"codexHome": f.Home}
		case "thread/loaded/list":
			if p["cursor"] == nil && len(ids) > 1 {
				result = map[string]any{"data": ids[:1], "nextCursor": "page2"}
			} else {
				if len(ids) > 1 {
					ids = ids[1:]
				}
				result = map[string]any{"data": append([]string{}, ids...)}
			}
		case "thread/read":
			f.Mu.Lock()
			slow := f.SlowRead[thread]
			f.Mu.Unlock()
			if slow {
				continue
			}
			if thread == ephemeral {
				// What Codex 0.166's TUI leaves loaded after naming a thread.
				d = map[string]any{"id": thread, "ephemeral": true, "path": nil, "threadSource": "thread_title", "cwd": f.Home, "status": map[string]any{"type": "active", "activeFlags": []string{}}}
			}
			result = map[string]any{"thread": d}
		case "thread/backgroundTerminals/list":
			result = map[string]any{"data": []any{}}
			if background != nil {
				result = background
			}
			if backgroundPages != nil {
				cursor, _ := p["cursor"].(string)
				result = backgroundPages[cursor]
			}
		case "thread/resume":
			result = map[string]any{"thread": d}
		case "turn/start":
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			fallthrough // its effort is the thread's from then on, as a settings update's
		case "thread/settings/update":
			f.Mu.Lock()
			if mod, ok := p["model"].(string); ok {
				f.ThreadModel = mod
			}
			if e, ok := p["effort"].(string); ok {
				f.ThreadEffort = e
			}
			f.Mu.Unlock()
		case "model/list":
			if models != nil {
				result = models
			}
		}
		f.PushTo(c, map[string]any{"id": m.ID, "result": result})
		f.Mu.Lock()
		request := f.ResumeRequest
		f.Mu.Unlock()
		if m.Method == "thread/resume" && request {
			f.PushTo(c, map[string]any{"id": 71, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": thread, "itemId": "cmd-1", "command": "printf synthetic"}})
		}
	}
}

func (f *Server) Push(v any) { f.Mu.Lock(); s := f.Socket; f.Mu.Unlock(); f.PushTo(s, v) }

func (f *Server) PushTo(socket *websocket.Conn, v any) {
	if socket == nil {
		return
	}
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = socket.Write(ctx, websocket.MessageText, b)
}

func (f *Server) Count(method string) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	n := 0
	for _, m := range f.Got {
		if m.Method == method {
			n++
		}
	}
	return n
}

func (f *Server) ReplyCount() int { f.Mu.Lock(); defer f.Mu.Unlock(); return len(f.Replies) }

func (f *Server) ReadCount(thread string) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	n := 0
	for _, m := range f.Got {
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if m.Method == "thread/read" && json.Unmarshal(m.Params, &p) == nil && p.ThreadID == thread {
			n++
		}
	}
	return n
}

// readCounts is how many thread/read calls each thread has had, counted in one pass.
func (f *Server) ReadCounts() map[string]int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	counts := map[string]int{}
	for _, m := range f.Got {
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if m.Method == "thread/read" && json.Unmarshal(m.Params, &p) == nil {
			counts[p.ThreadID]++
		}
	}
	return counts
}

func (f *Server) Sent(method string) []map[string]any {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var out []map[string]any
	for _, m := range f.Got {
		if m.Method == method {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

func (f *Server) Responds(response func(string, map[string]any) (any, bool)) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Response = response
}
func (f *Server) RejectMethod(method string, code int) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Reject, f.RejectCode, f.Drop = method, code, ""
}
