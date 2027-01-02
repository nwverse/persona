// Package lists reads and combines manager lists for the hub's HTTP routes.
//
//persona:layer application
package lists

import (
	"context"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/hub/routeowner"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host makes the hub's manager roster and transport available to reads.
type Host interface {
	Connected() []string
	Installed(context.Context) ([]string, error)
	DefaultOwner(context.Context) string
	DefaultOwnerOrErr(context.Context) (string, error)
	RequestOwner(http.ResponseWriter, *http.Request) (string, bool)
	Caller(*http.Request) (role, extension string, isExtension bool)
	Language(*http.Request) i18n.Lang
	Revoked(string) bool
	Capability(string, string) int
	Forward(http.ResponseWriter, *http.Request, string)
	RelayQuery(string) string
	ReadBody(http.ResponseWriter, *http.Request) ([]byte, error)
}

// State holds the list data shared across a hub's requests. Its zero value is ready to use.
type State struct {
	todoOwnersMu sync.RWMutex
	todoOwners   map[string]string
	todoAnswers  todoAnswers
	inboxAnswers inboxAnswers
	inboxForms   inboxForms
}

type Reader struct {
	state      *State
	host       Host
	selector   routeowner.Selector
	gzipWanted func(*http.Request) bool
	writers    *sync.Pool
}

func (s *State) Reader(host Host, selector routeowner.Selector, gzipWanted func(*http.Request) bool, writers *sync.Pool) Reader {
	return Reader{s, host, selector, gzipWanted, writers}
}

func (s *State) InboxChanged(id string)  { s.inboxAnswers.changed(id) }
func (s *State) RosterChanged()          { s.inboxAnswers.changedAll() }
func (s *State) ForgetManager(id string) { s.todoAnswers.forgetManager(id) }

func (h *State) TodoOwner(id string) string {
	if id == "" {
		return ""
	}
	h.todoOwnersMu.RLock()
	defer h.todoOwnersMu.RUnlock()
	return h.todoOwners[id]
}

func (h *State) NoteTodoOwner(id, manager string) {
	if id == "" || manager == "" {
		return
	}
	h.todoOwnersMu.Lock()
	if h.todoOwners == nil {
		h.todoOwners = make(map[string]string)
	}
	h.todoOwners[id] = manager
	h.todoOwnersMu.Unlock()
}

// InboxActivity reports active fetches and joined requests.
func (s *State) InboxActivity() (active, waiting int) {
	c := &s.inboxAnswers
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, call := range c.calls {
		waiting += call.waiters
	}
	return len(c.calls), waiting
}

func (s *State) LocalizedLists() int {
	c := &s.inboxForms
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.slots)
}

func (s *State) TodoBytes() int {
	c := &s.todoAnswers
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}
