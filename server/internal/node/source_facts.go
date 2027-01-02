package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// listRound is one session-list rebuild: what its sources share, and each source's own facts of the rebuild, which only
// that source reads and writes. A nil round, or a source's nil facts, look everything up each time.
type listRound struct {
	shared   sessionlist.Round
	fs       *sessionlist.Files
	rollouts *rolloutRound
	codex    *codexRound
	claude   *claudeRound
	agy      *agyRound

	inventory localext.ContextInventory
	// persona is ownPersonaOf, built once per rebuild (#22961).
	persona *ownPersona
	guests  sessionassistant.GuestDirMemo
	// assistantRoutes memoizes assistantSessionRoute within one rebuild.
	assistantRoutes map[string]assistantRouteMemo
}

type assistantRouteMemo struct {
	assistant bool
	cwd       string
}

func newListRound() *listRound {
	fs := sessionlist.NewFiles()
	rollouts := &rolloutRound{Pass: codexhistory.NewPass(fs.Stat), fs: fs, paginated: map[string]map[string]appdb.Thread{}}
	codex := &codexRound{rollouts: rollouts, unavailable: map[string]bool{}, liveRows: map[string]proto.Session{},
		desktop: map[string]bool{}, desktopQueue: map[string]string{}, desktopRun: map[string]bool{}, apps: map[string]*codexdesktop.Sidebar{},
		checkedRolloutPaths: map[string]bool{}}
	return &listRound{fs: fs, rollouts: rollouts, codex: codex, claude: &claudeRound{}, agy: &agyRound{}}
}

func (n *Node) newPollRound() *listRound {
	p := newListRound()
	if nodekit.PollExistsOn {
		p.fs.Poll(&n.pollExists, &n.pollDirNames, time.Now())
	}
	return p
}

// parts are the parts of p, all nil without a round.
func (p *listRound) parts() *listRound {
	if p == nil {
		return &listRound{}
	}
	return p
}

func (p *listRound) files() *sessionlist.Files   { return p.parts().fs }
func (p *listRound) rolloutFacts() *rolloutRound { return p.parts().rollouts }
func (p *listRound) codexFacts() *codexRound     { return p.parts().codex }
func (p *listRound) claudeFacts() *claudeRound   { return p.parts().claude }
func (p *listRound) agyFacts() *agyRound         { return p.parts().agy }

// ownPersona is n.ownPersonaOf, built once per pass (it follows links).
func (p *listRound) ownPersona(n *Node) ownPersona {
	if p == nil {
		return n.ownPersonaOf()
	}
	if p.persona == nil {
		homeReal := n.codexHomeAlias.Resolve(n.home, time.Now(), localpath.RealHome)
		o := ownPersonaWithHome(n.home, homeReal, p.files(), sessionassistant.GuestPathFold(), n.dir, identity.DataDir(n.home))
		p.persona = &o
	}
	return *p.persona
}

func (p *listRound) round() *sessionlist.Round {
	if p == nil {
		return nil
	}
	return &p.shared
}

func (n *Node) listing() sessionlist.Loop[*listRound] {
	return sessionlist.NewLoop[*listRound](n.publisher(), n.codexPool, n)
}
func (n *Node) NewFacts(poll bool) *listRound {
	if poll {
		return n.newPollRound()
	}
	return newListRound()
}
func (p *listRound) Evidence() (*sessionlist.Round, *codexhome.WriterSnapshot, int) {
	if p == nil {
		return nil, nil, 0
	}
	var writers *codexhome.WriterSnapshot
	if p.codex != nil {
		writers = p.codex.writers
	}
	return p.round(), writers, p.codex.missingHomes()
}
