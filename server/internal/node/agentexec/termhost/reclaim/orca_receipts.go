package reclaim

import (
	"sync"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// OrcaTerminals is the set of authenticated create receipts under the host process lock.
type OrcaTerminals struct{ owners map[string]orcaStartTerminal }

type orcaStartTerminal struct {
	id string // empty until a runtime that assigns its own session id is bound
	recordwire.OrcaTerminal
}

// Mark runs only after newTab created a terminal. An adopted pane
// and a retry in a kept pane never mint a new ownership record or task receipt.
func (tabs *OrcaTerminals) Mark(h *orcahost.Host, mu *sync.Mutex, pane host.PaneRef, id string, procStartMark func(int) string, task func(*recordwire.OrcaTerminal)) {
	t, _ := h.Created(pane.ID)
	if t.Handle == "" || t.IncarnationID == "" || t.WorktreeID == "" || !t.AcceptedCreateEnv || t.ProcessID <= 0 {
		return
	}
	start := procStartMark(t.ProcessID)
	if start == "" {
		return
	}
	h.BindCreation(pane.ID, t, func() {
		mu.Lock()
		defer mu.Unlock()
		owner := recordwire.OrcaTerminal{Pane: pane.String(), Workspace: t.WorktreeID, Handle: t.Handle,
			Incarnation: t.IncarnationID, RootPID: t.ProcessID, RootStart: start}
		task(&owner)
		if tabs.owners == nil {
			tabs.owners = map[string]orcaStartTerminal{}
		}
		tabs.owners[pane.ID] = orcaStartTerminal{id: id, OrcaTerminal: owner}
	})
}

func (tabs *OrcaTerminals) Claim(mu *sync.Mutex, pane, id string) *recordwire.OrcaTerminal {
	if !nodeclient.ValidSessionID(id) {
		return nil
	}
	ref := host.ParsePane(pane)
	if ref.Kind != host.Orca {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	start, ok := tabs.owners[ref.ID]
	if !ok || start.id != "" && start.id != id {
		return nil
	}
	start.id = id
	tabs.owners[ref.ID] = start
	return &start.OrcaTerminal
}

func (tabs *OrcaTerminals) Forget(mu *sync.Mutex, key string) {
	mu.Lock()
	defer mu.Unlock()
	delete(tabs.owners, key)
}

func (tabs *OrcaTerminals) Rebound(mu *sync.Mutex, key, previous string) {
	mu.Lock()
	defer mu.Unlock()
	if tabs.owners[key].id == previous {
		delete(tabs.owners, key)
	}
}
