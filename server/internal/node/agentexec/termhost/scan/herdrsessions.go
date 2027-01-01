package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Sessions remembers the blocked names and the ids seen in their panes.
// Its lock protects both lists. Reads of durable records and calls to the
// host, disk and peer run after the lock is released.
type Sessions struct {
	mu      sync.Mutex
	blocked termherdr.BlockedState
}

// Blocking binds changes to the directory where they are persisted.
type Blocking struct {
	sessions *Sessions
	dir      string
	logger   *log.Logger
}

func (s *Sessions) At(dir string, logger *log.Logger) Blocking {
	return Blocking{s, dir, logger}
}

// Apply applies the hub's blocked named herdr sessions list.
func (n Blocking) Apply(names []string, hosts *host.Registry, book *panes.PaneBook, streams *termhost.Streams, peer *rpc.Peer) bool {
	clean := proto.CleanBlockedHerdrSessions(names)
	n.sessions.mu.Lock()
	v := book.View()
	before := n.sessions.blocked.Names()
	newlyBlocked := map[string]bool{}
	for _, name := range clean {
		if !slices.Contains(before, name) {
			newlyBlocked[name] = true
		}
	}
	// Remember live sessions bound to newly blocked named sessions so their on-disk transcripts do not fall through to the offline list once herdrHost stops listing their panes.
	if len(newlyBlocked) > 0 {
		for sid, a := range v.Agents() {
			if sess := PaneSession(a.PaneID); newlyBlocked[sess] {
				n.sessions.blocked.NoteID(sid, sess)
			}
		}
		for pane, sid := range v.All() {
			if sess := PaneSession(pane); newlyBlocked[sess] && sid != "" {
				n.sessions.blocked.NoteID(sid, sess)
			}
		}
	}
	n.sessions.blocked.SetNames(clean)
	changed := !slices.Equal(before, clean)
	n.sessions.mu.Unlock()

	n.Sync(hosts)
	if !changed {
		return false
	}
	n.save()
	if len(newlyBlocked) > 0 {
		n.endBlockedHerdrStreams(newlyBlocked, book, streams, peer)
	}
	return true
}

// Sync hands the node's blocked named session list to the active herdrHost (if any).
func (n Blocking) Sync(hosts *host.Registry) {
	if hosts == nil {
		return
	}
	h, ok := hosts.Get(host.Herdr).(interface{ NamedSessions() *classic.Sessions })
	if !ok || h.NamedSessions() == nil {
		return
	}
	n.sessions.mu.Lock()
	blocked := n.sessions.blocked.Names()
	n.sessions.mu.Unlock()
	h.NamedSessions().SetBlocked(blocked)
}

func (n Blocking) endBlockedHerdrStreams(blocked map[string]bool, book *panes.PaneBook, streams *termhost.Streams, peer *rpc.Peer) {
	n.sessions.mu.Lock()
	v := book.View()
	ended := streams.Take(func(id string) bool {
		sess := ""
		if pane, ok := strings.CutPrefix(id, "pane:"); ok {
			sess = PaneSession(pane)
		} else if a, ok := v.AgentOK(id); ok {
			sess = PaneSession(a.PaneID)
		} else if mapped := n.sessions.blocked.ID(id); mapped != "" {
			sess = mapped
		}
		return blocked[sess]
	})
	n.sessions.mu.Unlock()
	streams.End(peer, ended, "this herdr session is blocked in Persona settings")
}

// Has reports whether named herdr session name is blocked.
func (n Blocking) Has(name string) bool {
	if name == "" {
		return false
	}
	n.sessions.mu.Lock()
	defer n.sessions.mu.Unlock()
	return n.sessions.blocked.Has(name)
}

// PaneSession returns the named herdr session of pane ("" for the default server or non-herdr panes).
func PaneSession(pane string) string {
	if pane == "" {
		return ""
	}
	ref := host.ParsePane(pane)
	if ref.Kind != host.Herdr {
		return ""
	}
	session, _ := herdr.SplitID(ref.ID)
	return session
}

// PaneBlocked reports whether pane belongs to a blocked named herdr session.
func (n Blocking) PaneBlocked(pane string) bool {
	return n.Has(PaneSession(pane))
}

// Note remembers that session sid ran inside named herdr session sess (while sess is blocked).
func (n Blocking) Note(sid, sess string) bool {
	if sid == "" || sess == "" {
		return false
	}
	n.sessions.mu.Lock()
	changed := n.sessions.blocked.Has(sess) && n.sessions.blocked.NoteID(sid, sess)
	n.sessions.mu.Unlock()
	if !changed { // every list names the sessions again: nothing to write, and the offline list stays
		return false
	}
	n.save()
	return true
}

// Contains reports whether sid belongs to a currently blocked named herdr session.
func (n Blocking) Contains(sid string, records *record.Store) bool {
	if sid == "" {
		return false
	}
	n.sessions.mu.Lock()
	if n.sessions.blocked.Empty() {
		n.sessions.mu.Unlock()
		return false
	}
	sess := n.sessions.blocked.ID(sid)
	blocked := sess != "" && n.sessions.blocked.Has(sess)
	n.sessions.mu.Unlock()
	if !blocked && records != nil {
		if st, ok := records.Get(sid); ok && st.Pane() != "" {
			blocked = n.PaneBlocked(st.Pane())
		}
	}
	return blocked
}

func (n Blocking) Load() {
	if n.dir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(n.dir, termherdr.BlockedSessionsFile))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			n.logger.Printf("blocked herdr sessions: %v", err)
		}
		return
	}
	var disk termherdr.BlockedSessionsDisk
	if err := json.Unmarshal(b, &disk); err != nil {
		n.logger.Printf("blocked herdr sessions: %v", err)
		return
	}
	blocked, ids := termherdr.CleanBlockedDisk(disk)
	n.sessions.mu.Lock()
	n.sessions.blocked.Load(blocked, ids)
	n.sessions.mu.Unlock()
}

func (n Blocking) save() {
	if n.dir == "" {
		return
	}
	n.sessions.mu.Lock()
	disk := n.sessions.blocked.Disk()
	n.sessions.mu.Unlock()
	if disk.Blocked == nil {
		disk.Blocked = []string{}
	}
	b, _ := json.Marshal(disk)
	if err := localpath.WriteAtomic(filepath.Join(n.dir, termherdr.BlockedSessionsFile), bytes.NewReader(b)); err != nil {
		n.logger.Printf("blocked herdr sessions: %v", err)
	}
}

// ListHerdrSessions answers herdr.sessions.list: every configurable named herdr session (excluding default and persona-* data-dir sessions), sorted by name; no params.
func ListHerdrSessions(ctx context.Context, hosts *host.Registry) (any, error) {
	var c *herdr.Client
	if hosts != nil {
		if h, ok := hosts.Get(host.Herdr).(interface{ Client() *herdr.Client }); ok && h.Client() != nil {
			c = h.Client()
		}
	}
	if c == nil {
		c = herdr.New()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	infos, err := c.ListSessions(cctx)
	if err != nil {
		return nil, err
	}
	names := make([]termherdr.NamedSessionInfo, 0, len(infos))
	for _, info := range infos {
		names = append(names, termherdr.NamedSessionInfo{Name: info.Name, Default: info.Default, Running: info.Running})
	}
	out := termherdr.FilterNamedSessions(names, herdr.IsOwnSession)
	return struct {
		Sessions []termherdr.NamedSession `json:"sessions"`
	}{out}, nil
}
