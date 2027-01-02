package book

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/sourcereport"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
)

// Book owns the live to-do rows, their history, indexes and the write locks that order them against store writes.
// Every field is private to this package: the assistant root and other domains reach rows and facts only through the
// named operations on Book, which take the locks and return detached values.
type Book struct {
	loading records.InventoryLoad
	window  records.Window[Todo]
	history *records.TodoHistory[Supervision]

	mu         sync.RWMutex
	writing    sync.Mutex
	loaded     bool
	gen        atomic.Uint64
	workCache  convworkapply.Cache
	indexCache fleetinventory.TodoIndexCache
	cutoffs    fleetstate.CutoffIndex[Todo]

	marks taskapp.SomedayMarks

	rows             map[string]*Todo
	childrenByTodo   todoMembership
	closedByRelation todoMembership
	byWorkIdentity   todoMembership
	deleted          fleetinventory.DeletedTodos
	activeBySession  map[[2]string]string
	refusedResumes   map[resumeAttempt]time.Time
	snapshotSyncing  map[[2]string]bool
	spacesByKey      map[string]string
	botmux           map[string]botmuxSeen

	tokens *tokens.Sync

	deliverables taskapp.DeliverableFlight

	reports sourcereport.Reports
	imports lifecycle.Importer

	remindOnce  sync.Once
	remindWake  chan struct{}
	reclaimWake managedworkspace.ReclaimWake

	markers *wakemarks.Markers

	// reviewWriting serializes supervision-ledger writes. Taken after writing and before mu where a write needs both.
	reviewWriting sync.Mutex
	// roundEpochs is protected by reviewWriting and distinguishes a new supervision round from a scope reset.
	roundEpochs map[string]uint64
	// planApprovalMu serializes pending-plan snapshot refresh against card scans and the row read.
	planApprovalMu sync.Mutex

	cfg Config
}

// todoMembership indexes follow the same lock and write order as the to-do book.
type todoMembership map[string]map[string]struct{}

// resumeAttempt is a supervisor's attempt to resume one of its task's Agents.
type resumeAttempt struct {
	todo, reviewer string
	agent          SessionRef
}

// botmuxSeen is what a machine's last list said of its botmux sessions.
type botmuxSeen struct {
	chats      map[string]string
	dispatched map[string]string
	at         time.Time
}
