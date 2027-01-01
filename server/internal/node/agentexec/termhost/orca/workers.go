package orca

import (
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
)

// maxWorkerHeads bounds WorkerHeads.
const maxWorkerHeads = 4096

// workerHead is what a worker's transcript says: the coordinator's Orca session id ("" when the preamble names none),
// and whether it is a copy of a worker's history (a fork the user branched off a worker, which is the user's own
// conversation and no worker).
type workerHead struct {
	coordinator string
	fork        bool
}

// WorkerHeads remembers the sessions whose transcript opens with Orca's dispatch preamble, by session id. A first
// prompt never changes, so an entry stays; the map is cleared past maxWorkerHeads.
type WorkerHeads struct {
	mu  sync.Mutex
	ids map[string]workerHead
}

// ForkInfo reads the fork origin of a transcript path: parent session id and whether the first record is whole. The
// node supplies its cached transcript reader.
type ForkInfo func(path string) (parent string, whole bool)

// Note records session id's first prompt, its transcript at path, when it is a worker's.
func (h *WorkerHeads) Note(id, first, path string, fork ForkInfo) {
	coordinator, ok := orcahost.DispatchOf(first)
	if !ok || id == "" {
		return
	}
	h.mu.Lock()
	_, known := h.ids[id]
	h.mu.Unlock()
	if known {
		return
	}
	head := workerHead{coordinator: coordinator}
	if path != "" && fork != nil {
		parent, whole := fork(path)
		if !whole {
			return // its first record is still being written: the next list notes it
		}
		head.fork = parent != ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil || len(h.ids) >= maxWorkerHeads {
		h.ids = map[string]workerHead{}
	}
	h.ids[id] = head
}

// Of is the coordinator's Orca session id of session id, when Note found it a worker.
func (h *WorkerHeads) Of(id string) (coordinator string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head, ok := h.ids[id]
	return head.coordinator, ok && !head.fork
}
