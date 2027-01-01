package registry

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReportedMachines is what is kept: by manager, by machine.
type ReportedMachines map[string]map[string]ReportedEntry

// ReportedEntry is one of a manager's machines as it last reported it.
type ReportedEntry = reportedEntry

type reportedEntry struct {
	// Cfg is the entry as the manager has it (a manager from before sends none: the one the hub handed it).
	Cfg json.RawMessage `json:"cfg"`
	// Info is the computer as its node last described itself (none: not seen since the manager had it).
	Info     proto.NodeInfo `json:"info,omitzero"`
	LastSeen time.Time      `json:"last_seen,omitzero"`
	// Tailcat: the entry has a tailcat address (left out of Cfg).
	Tailcat bool `json:"tailcat,omitempty"`
}

type deviceState[C comparable] struct {
	transportOwners map[string]string // manager-owned transport aliases, no session mapping
	mu              sync.Mutex
	// entries are hub.json's machines and those the admin page added since (handed to the manager).
	entries []Entry
	// absorbed: a hub.json entry whose computer another entry has → that machine's id; recEntries: this hub's
	// computers as its mesh record lists them (what each one's manager says of reaching it), by manager.
	absorbed   map[string]string
	recEntries map[string][]devicewire.RecMachine
	// reported: what each manager last reported of its own machines (machine_entries.go), kept in hub_settings;
	// reportedRead: the setting was read into it (at start, or before a write since); reportedForgot, entriesForgot:
	// the managers removed since, the machines removed since, not taken back from the setting read late; refused:
	// the ids each manager's last report named that are not its own (logged once); reportedDue: a write is to go;
	// reportedSaved: the last write; reportedSave keeps writes one at a time.
	reported         ReportedMachines
	reportedSince    map[string]bool // the managers that reported since the hub started
	reportedRead     bool
	reportedForgot   map[string]bool
	entriesForgot    map[string]bool
	refused          map[string]map[string]bool
	reportedDue      bool
	reportedDeferred bool
	reportedSaved    time.Time
	reportedSave     sync.Mutex
	// kept: the machines their manager keeps in its own list, out of hub.json (machines_kept.go), machine → manager;
	// keptRead: that is what machinesKeptKey holds. putTried: the hub.json machines put to their manager's own list
	// (settleOwnList), each once per manager. left: machinesLeftKey, the machines the hub took away from a manager.
	kept, left map[string]string
	keptRead   bool
	putTried   map[string]string
	// ownListHeld: each manager's last report said it holds its own list in its manager.json (States.OwnList);
	// lastNamed: the entries its last report named (accepted or not); settleDue: a settleOwnList waits for it;
	// saidLost: the kept machines its list lacked, said once; warnedOld: the keepers whose build lost machines.own,
	// said once.
	ownListHeld map[string]bool
	lastNamed   map[string]map[string]bool
	settleDue   map[string]bool
	saidLost    map[string]bool
	warnedOld   map[string]bool
	// up is closed while its manager is connected and has reported its machines, by manager (upChanLocked makes one):
	// what a machine's reachability, a call to its node and its manager's devices.list "complete" read. The state is
	// each manager's own, never the carrier's for everyone: one flag made the carrier's restart show the other
	// managers' machines unreachable and their lists incomplete, and let a call to another manager's machine fail at
	// once while the hub's start showed it online (#6795). warmUntil: a hub just restarted, the machines shown as
	// before; until then a call waits for a manager that has not reported since the start (reportedSince).
	up        map[string]chan struct{}
	upOpen    map[string]bool
	warmUntil time.Time
	// The last accepted bus epoch survives disconnect until the next manager takes over.
	conns map[string]int64
	// fresh: the manager's connection is new (by manager); at its first report the hub asks it to watch what the
	// apps watch.
	fresh map[string]bool
	// sent is the config last handed over; sentConn is the busConn it went to; pushMu serializes
	// devicesHello and devices.config pushes per manager; due: a devices.config is to go out.
	sent     map[string][]byte      // by manager
	sentConn map[string]C           // by manager
	pushMu   map[string]*sync.Mutex // by manager
	// Node feature pushes take turns and each reads the current default manager before sending.
	nodeFeaturesMu       sync.Mutex
	nodeFeaturesDisabled []string
	// owners keeps which hub.json machine another manager carries and the
	// dedicated-machine reservations, with its read/failed state (assignment.Book).
	owners assignment.Book
	// moving keeps moves one at a time: each writes the whole table, from the one before it (moveMachine).
	moving        sync.Mutex
	due           bool
	nodeUpdateDue bool // an explicit policy write also requests a fresh package check
	started       bool
	fleetReady    bool // startDevices finished the initial fleet; late kept-list reads reconcile recovered machines
}
