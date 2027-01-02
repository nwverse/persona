// Package spaceclose closes a whole space (#19120, docs/protocol/protocol.md "Close a space"): a preview of what would
// happen to each of its Agents and to its herdr workspace, a confirmation that archives and closes each Agent the way
// "Archive and close" does one and then closes the workspace, and an undo that restores what the close archived. It
// reaches the rest of the assistant only through its Host and its construction-time archive collaborator, and the root
// reaches it only through its exported names. The archive itself lives in agent/archive.
//
//persona:layer application
package spaceclose

import (
	"context"
	"net/http"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ArchiveService is the independent archive collaborator (*agentarchive.Owner) wired at construction.
type ArchiveService interface {
	Inventory(ctx context.Context, machine string) ([]proto.Session, bool, error)
	ArchiveAndClose(ctx context.Context, machine, id string) (agentarchive.CloseResult, error)
	Set(ctx context.Context, machine, id string, archived bool) (proto.Session, error)
	WriteError(w http.ResponseWriter, err error)
}

var _ ArchiveService = (*agentarchive.Owner)(nil)

// Option configures construction-time collaborators on Component.
type Option func(*Component)

// WithArchives wires the archive collaborator (*agentarchive.Owner); nil fails closed without panic or partial closes.
func WithArchives(fn func() ArchiveService) Option { return func(c *Component) { c.archivesOf = fn } }

// Host is what space close takes from the rest of the assistant beyond platform.Routes and its archive collaborator.
type Host interface {
	platform.Routes

	Call(ctx context.Context, device, method string, params, out any) error
	Logf(format string, args ...any)
	MachineID(id string) (string, bool)
	PublishList(machine string) []proto.Session
}

// Component is the space close on one Book.
type Component struct {
	host                       Host
	book                       *Book
	archivesOf                 func() ArchiveService
	archiveTimeout             time.Duration
	closed, notRunning, failed string
}

// New constructs Component on h and b with the archive-and-close outcomes and construction options.
func New(h Host, b *Book, archiveTimeout time.Duration, closed, notRunning, failed string, opts ...Option) *Component {
	c := &Component{host: h, book: b, archiveTimeout: archiveTimeout, closed: closed, notRunning: notRunning, failed: failed}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) archives() ArchiveService {
	if c == nil || c.archivesOf == nil {
		return nil
	}
	return c.archivesOf()
}
