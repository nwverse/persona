package assistant

import (
	"context"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spaceclose"
	"github.com/nwverse/persona/server/internal/proto"
)

// The space close's side of the root package (#7891, #19120, internal/assistant/spaceclose): the Service field's type,
// the route's binding, the names the rest of the package calls it by, and the Host it reaches the rest of the
// assistant through. Closing a space (docs/protocol/protocol.md "Close a space") is the component's; archive mutations
// go directly to the independent agent/archive collaborator wired at construction.

// spaceCloseBook is what the space close keeps in memory: service.go's spaceCloses field, which the component reads
// and writes.
type spaceCloseBook = spaceclose.Book

// What a preview says will happen to an Agent and what happens to the workspace, under their old names: the root's
// space close tests compare the answers with them.
const (
	spaceCloseWillClose      = spaceclose.WillClose
	spaceCloseWillArchive    = spaceclose.WillArchive
	spaceCloseBlocked        = spaceclose.Blocked
	spaceCloseWorkspaceClose = spaceclose.WorkspaceClose
	spaceCloseWorkspaceKeep  = spaceclose.WorkspaceKeep
	spaceCloseWorkspaceDone  = spaceclose.WorkspaceDone
)

// spaceCloseRoutes binds the space close's route (service.go). The handler keeps the component made here, the only
// one the root makes: it holds no state but the Service's spaceCloses field, which it reads and writes on every
// request.
func (svc *Service) spaceCloseRoutes() {
	spaceclose.New(
		spaceCloseHost{Routes: svc, s: svc},
		&svc.spaceCloses,
		agentarchive.Timeout,
		agentarchive.CloseClosed,
		agentarchive.CloseNotRunning,
		agentarchive.CloseFailed,
		spaceclose.WithArchives(func() spaceclose.ArchiveService { return svc.archives() }),
	).Routes()
}

// spaceCloseHost is the space close's Host: the Service it forwards to, held in a field (platform_host.go says why).
type spaceCloseHost struct {
	platform.Routes
	s *Service
}

var _ spaceclose.Host = spaceCloseHost{}

func (h spaceCloseHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}

func (h spaceCloseHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (h spaceCloseHost) MachineID(id string) (string, bool) {
	m, ok := h.s.fleetMachineByID(id, false)
	return m.ID, ok
}

func (h spaceCloseHost) PublishList(machine string) []proto.Session { return h.s.publishList(machine) }
