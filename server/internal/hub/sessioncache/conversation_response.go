package sessioncache

import (
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Conversations keeps one machine's permanent tombstones and the response
// fences shared by inventory, deletion acknowledgements, HTTP and WebSocket.
// The machine list lock protects rows. Always acquire response fences first.
type Conversations struct {
	rows           map[string]proto.Session
	responseMu     sync.Mutex
	responseFences map[string]*conversationResponseFence
}

type conversationResponseFence struct {
	mu    sync.Mutex
	users int
}

// QueueBacklog commits one already-read transcript frame. The
// callback only enqueues locally; no network/body write holds this fence.
func (m *Conversations) QueueBacklog(id string, deleted func(string) bool, queue func()) bool {
	unlock := m.LockResponse(id)
	defer unlock()
	if deleted(id) {
		return false
	}
	queue()
	return true
}

// Fences exist only while a header commit or a deletion uses them, not for
// every id ever requested. RPC reads and response bodies hold no fence.
func (m *Conversations) LockResponse(id string) func() {
	m.responseMu.Lock()
	if m.responseFences == nil {
		m.responseFences = map[string]*conversationResponseFence{}
	}
	f := m.responseFences[id]
	if f == nil {
		f = &conversationResponseFence{}
		m.responseFences[id] = f
	}
	f.users++
	m.responseMu.Unlock()
	f.mu.Lock()
	return func() {
		f.mu.Unlock()
		m.responseMu.Lock()
		f.users--
		if f.users == 0 {
			delete(m.responseFences, id)
		}
		m.responseMu.Unlock()
	}
}

func (m *Conversations) Writer(w http.ResponseWriter, id string, deleted func(string) bool) http.ResponseWriter {
	return &conversationResponseWriter{ResponseWriter: w, fences: m, deleted: deleted, id: id, header: w.Header().Clone()}
}

// A response is committed when its headers are written. A deletion cannot be
// acknowledged ahead of that commit and then let it start exposing old data.
// Bytes of a response already committed before deletion may still be in flight.
type conversationResponseWriter struct {
	http.ResponseWriter
	fences            *Conversations
	deleted           func(string) bool
	id                string
	header            http.Header
	committed, denied bool
}

func (w *conversationResponseWriter) Header() http.Header         { return w.header }
func (w *conversationResponseWriter) Lang() i18n.Lang             { return i18n.OfWriter(w.ResponseWriter) }
func (w *conversationResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *conversationResponseWriter) WriteHeader(status int) {
	if w.committed {
		return
	}
	unlock := w.fences.LockResponse(w.id)
	defer unlock()
	w.committed = true
	if w.deleted(w.id) {
		w.denied = true
		apierr.WriteCode(w.ResponseWriter, http.StatusGone, "conversation_deleted", i18n.Err("assistant-conversation_delete.deleted"))
		return
	}
	for key, values := range w.header {
		w.ResponseWriter.Header()[key] = values
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *conversationResponseWriter) Write(body []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	if w.denied {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}
func (w *conversationResponseWriter) Flush() {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	if !w.denied {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

// ResponseContended reports whether another commit or deletion is waiting on this session.
func (m *Conversations) ResponseContended(id string) bool {
	m.responseMu.Lock()
	defer m.responseMu.Unlock()
	f := m.responseFences[id]
	return f != nil && f.users >= 2
}
