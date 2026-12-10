// Package tooltelemetry records Manager-scoped capability usage and owns the loading controls and reports.
//
//persona:layer application
package tooltelemetry

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

const (
	flushInterval = 30 * time.Second
	flushTimeout  = 3 * time.Second
)

// Database is the Manager's Postgres store.
type Database interface {
	Transaction(context.Context, func(pgx.Tx) error) error
}

// DatabaseOf narrows the Manager's store to the capability component's database port.
func DatabaseOf(store any) Database {
	database, _ := store.(Database)
	return database
}

// Component owns the capability state for one Manager process.
type Component struct {
	managerID string
	database  func() Database
	logf      func(string, ...any)

	mu      sync.Mutex
	pending map[bucketKey]dailyRow
	closed  bool
}

func New(managerID string, database func() Database, logf func(string, ...any)) *Component {
	return &Component{managerID: managerID, database: database, logf: logf}
}

type bucketKey struct {
	day   string
	kind  assistantwire.CapabilityKind
	name  string
	scene string
}

// Record adds a completed call to its UTC day bucket. Passive MCP and skill observers can call this with their
// resolved capability name. The recorder accepts only identity and timing/outcome metadata.
func (c *Component) Record(kind assistantwire.CapabilityKind, name string, scene toolfold.Scene, folded, failed bool, duration time.Duration, at time.Time) {
	if c == nil || !kind.Valid() || !validName(name) || !scene.Valid() {
		return
	}
	at = at.UTC()
	key := bucketKey{day: at.Format(time.DateOnly), kind: kind, name: name, scene: scene.Name()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.pending == nil {
		c.pending = make(map[bucketKey]dailyRow)
	}
	row := c.pending[key]
	row.CallsTotal++
	if folded {
		row.CallsFolded++
	} else {
		row.CallsDirect++
	}
	if failed {
		row.CallsError++
	}
	row.TotalDurationMS += max(0, duration.Milliseconds())
	if at.After(row.LastUsedAt) {
		row.LastUsedAt = at
	}
	c.pending[key] = row
}

func validName(name string) bool {
	if len(name) == 0 || len(name) > 255 {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.') {
			return false
		}
	}
	return true
}

// Start starts the periodic writer. The returned stop function waits for a bounded final flush after the Manager
// drains its in-flight calls. Record and the writer never hold the bucket lock during database access.
func (c *Component) Start() func() {
	if c == nil {
		return func() {}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(flushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.flush(false)
			case <-stop:
				c.flush(true)
				return
			}
		}
	}()
	return func() { close(stop); <-done }
}
