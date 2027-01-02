package stream

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Missing is the local read error, before an RPC translates it into a reason.
type Missing struct{ id string }

func NotFound(id string) Missing { return Missing{id} }
func (e Missing) ID() string     { return e.id }

func (e Missing) Error() string { return fmt.Sprintf("transcript for session %s not found", e.id) }

const SubagentSep = "@"

type LocalSource interface {
	TranscriptPath(string) string
	SubagentFile(string) (*transcript.File, error)
	ApplyPersistedRewind(string, *transcript.File)
}
type Projection interface {
	CodexAppHistoryChat(string) (codexdaemon.Source, appdb.Thread, bool)
	CodexAppHistoryDir() string
	RefreshCodexAppHistory(string) error
}

type Files[W comparable] struct {
	mu               *sync.Mutex
	localTranscripts *transcriptindex.LocalCache
	watchBook        *transcriptindex.WatchBook[W]
	runtimes         *runtimeowner.Directory
	panes            *panes.PaneBook
	processes        *nodeassistant.Owner
	source           LocalSource
	db               Projection
}

func NewFiles[W comparable](mu *sync.Mutex, cache *transcriptindex.LocalCache, watches *transcriptindex.WatchBook[W], runtimes *runtimeowner.Directory, live *panes.PaneBook, processes *nodeassistant.Owner, source LocalSource, db Projection) Files[W] {
	return Files[W]{mu, cache, watches, runtimes, live, processes, source, db}
}

func (n Files[W]) Open(id string) (*transcript.File, error) {
	n.db.RefreshCodexAppHistory(id) // a Codex App chat with no rollout: its history written out of the App's database (codex_apphistory.go)
	return n.Load(id)
}

func (n Files[W]) Export(id string) (*transcript.File, error) {
	unsupported := func() error {
		return sessionexec.Refusal(proto.CodeNodeOutdated, "The transcript is a database history projection.", nil)
	}
	if _, _, projected := n.db.CodexAppHistoryChat(id); projected {
		return nil, unsupported()
	}
	f, err := n.Load(id)
	if err != nil {
		return nil, err
	}
	// Refuse a cached projection even when its database can no longer name
	// the session. The readable JSONL would still be stale.
	if dir := n.db.CodexAppHistoryDir(); dir != "" && filepath.Dir(f.Where()) == filepath.Clean(dir) {
		return nil, unsupported()
	}
	return f, nil
}

func (n Files[W]) Load(id string) (*transcript.File, error) {
	n.mu.Lock()
	f := n.localTranscripts.Files().Get(id)
	if f != nil {
		n.localTranscripts.Files().Touch(id)
		n.Evict() // what was parsed since counts too
	}
	n.mu.Unlock()
	if f != nil {
		n.FollowCopy(id, f)
		return f, nil
	}
	if _, _, sub := subagentlife.SplitID(id); sub {
		var err error
		if f, err = n.source.SubagentFile(id); err != nil {
			return nil, err
		}
	} else if parent, agent, ok := strings.Cut(id, SubagentSep); ok && n.runtimes.TranscriptOf(parent) != "" {
		// A subagent of a runtime's session whose conversation is a Claude transcript: that transcript's subagent.
		var err error
		if f, err = n.source.SubagentFile(n.runtimes.TranscriptOf(parent) + SubagentSep + agent); err != nil {
			return nil, err
		}
	} else {
		p := n.source.TranscriptPath(id)
		if p == "" {
			return nil, NotFound(id)
		}
		f = transcript.NewFile(p)
	}
	n.mu.Lock()
	created := false
	f, created = n.localTranscripts.Files().Install(id, f)
	n.localTranscripts.Files().Touch(id)
	n.Evict()
	n.mu.Unlock()
	if created {
		n.source.ApplyPersistedRewind(id, f)
	}
	return f, nil
}

// FollowCopy points an open transcript at the file the path lookup selects now, when that is another: moved since it was
// opened (a Codex thread archived or restored), or a newer copy took over (resumed in another project or profile, or
// copied when its working directory moved). The session list's rev and updated_at read that file, so the items must
// too (#1423). Relocate to another inode starts over. moved says it pointed the transcript elsewhere.
func (n Files[W]) FollowCopy(id string, f *transcript.File) (moved bool) {
	if p := n.source.TranscriptPath(id); p != "" && p != f.Where() {
		f.Relocate(p)
		return true
	}
	return false
}

// MaxFiles caps the transcripts kept parsed in memory: every session ever opened used to stay, items and all.
const MaxFiles = 48

// Evict drops the least recently used parsed transcripts of offline sessions nobody watches, down to MaxFiles
// with the live ones and within nodekit's bounds for idle ones. Live sessions (terminal agents and running headless
// assistant processes) stay so the phone never waits for a cold parse. Reopening one parses the file again; its
// history stays the same (same file, same first line). Callers hold n.mu.
func (n Files[W]) Evict() {
	book := n.localTranscripts.Files()
	var idle []string
	for _, id := range book.IDs() {
		_, watched := n.watchBook.Active(id)
		_, live := n.panes.View().AgentOK(id)
		p := n.processes.Session(id)
		if !watched && !live && (p == nil || !p.Alive()) {
			idle = append(idle, id)
		}
	}
	for _, id := range nodekit.IdleTranscriptsToDrop(idle, book.Count()-len(idle), MaxFiles, book.Used,
		book.ParsedBytes) {
		book.Delete(id)
	}
}
