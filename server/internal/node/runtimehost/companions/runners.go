package companions

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// Runners connects launches and stream attachment to the existing runner host.
type Runners interface {
	Launch(context.Context, string, string, runnerproto.Child) (*assistant.Runner, error)
	Attach(sessionhost.Hosted, *noderunner.Client, runnerproto.Metadata) (*assistant.Runner, error)
	Pending() ([]sessionhost.Hosted, bool)
	Armed() bool
	CanTransfer() bool
}

// Records operates on the process-wide runner records, including the exact
// applied cursor captured when a live runner is handed off.
type Records interface {
	Track(*assistant.Runner, func() ([]byte, error))
	Untrack(*assistant.Runner)
	Active(string) bool
	Refresh(*assistant.Runner)
	Retire(string, string)
	HandOff(*assistant.Runner) ([]byte, uint64, bool)
}

type Hosting struct {
	records     Records
	transfer    resident.CompanionTransfer
	reclaimWait time.Duration
}

func NewHosting(records Records, t resident.CompanionTransfer, reclaimWait time.Duration) Hosting {
	return Hosting{records, t, reclaimWait}
}
