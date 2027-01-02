package node

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/resident/hosted"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
)

// RuntimeConfig assembles the process-wide directory, runner transfer store
// and launch environment before any manager connection exists.
func RuntimeConfig(dataDir string) runtimehost.Config {
	return runtimeConfig(dataDir, nil, nil, companionEnv{}, companions.AgySettings{})
}

func runtimeConfig(dataDir string, logger *log.Logger, dir *runtimeowner.Directory, env companions.ProcessEnv, settings companions.AgySettings) runtimehost.Config {
	if logger == nil {
		logger = log.New(errreport.Stderr, "node: ", log.LstdFlags|log.Lmsgprefix)
	}
	if dir == nil {
		dir = runtimeowner.NewWith(resident.NewCardTimes(dataDir), logger.Printf, runtimeowner.NewTiming().WithPresenceNow(func() time.Time { return agyPresenceNow() }))
	}
	cfg := companions.NewConfig(dataDir, ownProgram(), light.Home(), distroNodeDir, agentSystemDirs, logger)
	transfer := resident.CompanionTransfer{DataDir: dataDir, Records: hosted.RunnerRecords, RecordDir: hosted.CompanionRecordDir(dataDir), Logf: logger.Printf}
	runners := hosted.NewRunners(dataDir, runnerHandoverPossible)
	hosting := companions.NewHosting(runners, transfer, hosted.ReclaimRunnersWait)
	return runtimehost.NewConfig(dataDir, logger, dir, runtimeReports{}, runtimePrograms{}, nodeLineage).WithCompanions(cfg, env, companionRunners{runners}, hosting, settings)
}

type companionEnv struct{}

func (companionEnv) SystemProxy(ctx context.Context, env []string) []string {
	return withSystemProxyEnv(ctx, env)
}

func (companionEnv) ShellProxy(ctx context.Context, env []string) []string {
	return withShellProxyEnv(ctx, env)
}

type runtimeCalls struct{ n *Node }
type runtimeProofs struct{ n *Node }
type runtimeLocal struct{ n *Node }
type runtimeFlights struct{ n *Node }
type runtimeReports struct{ n *Node }
type runtimeLists struct {
	runtimeReports
	switchConnection
	livePort
}

func (n *Node) attachRuntime(rh *runtimehost.Host) *runtimehost.Attachment {
	if n.runtimeHost != rh {
		n.runtimeHost = rh
	}
	if n.runtimes != rh.Directory() {
		n.runtimes = rh.Directory()
	}
	n.runtimes.NoteCodexHomes(n.codexPool.KnownExternalHomes()...)
	lists := runtimeLists{runtimeReports{n}, switchConnection{n}, livePort{n}}
	hub := runtimehost.NewHub(&n.runtimeLink, n.peer, n.home, n.dir, runtimeCalls{n}, runtimeProofs{n}, lists, runtimeLocal{n}, runtimeFlights{n})
	return rh.Attach(hub, n.listPolicy.KeepSessionIDs())
}

func (p runtimeProofs) WorkerBound(h *runtimeowner.Conn, id string) bool {
	return !p.n.RecordsLoaded() || p.n.assistantCallers().RuntimeWorkerBoundToSession(h, id)
}
func (p runtimeProofs) Policy() execpolicy.Snapshot { return p.n.commands.Policy().Snapshot() }
func (p runtimeProofs) ReadonlyOffer(h *runtimeowner.Conn) ([]string, bool) {
	return agentBehind(h).readonlyOffer(p.n)
}
func (p runtimeCalls) VisitorCheck(ctx context.Context) (string, func(string) bool, error) {
	loaded := p.n.awaitStateLoaded(ctx)
	return p.n.bin, p.n.sessionFlags().Visitor, loaded
}
func (runtimeReports) Extras(h *runtimeowner.Conn, push runtimeowner.ListPush, params json.RawMessage, count int) (runtimeowner.ListPush, runtimewire.RowExtras) {
	if h.ReportsInput() {
		push = push.WithWaits(runtimeInputReports(params))
	}
	if localAgyCompactionRuntime(h) {
		push = push.WithAgy(agyRowExtrasFrom(params))
	}
	return push, runtimeRowExtras(params, count)
}
func runtimeRowExtras(params json.RawMessage, rows int) runtimewire.RowExtras {
	resume, transcripts, earlier, threads, agyConversations, unlisted, said, held, ok := runtimeextras.ParseSessionRowExtras(params, rows, runtimeowner.ValidID, validID, func(u []string) map[string]bool { return runtimereg.UnlistedSet(u, validID) }, namesTranscript, namesCodexThread, parseAgyConversation, cleanBackgroundHeld)
	if ok {
		return runtimewire.RowExtras{Resume: resume, Transcripts: transcripts, Earlier: earlier, Threads: threads, AgyConversations: agyConversations, Unlisted: unlisted, UnlistedSaid: said, Held: held}
	}
	fallbackUnlisted, fallbackSaid := runtimereg.ParseUnlistedTranscripts(params, validID)
	return runtimewire.RowExtras{Resume: runtimeextras.ResumeArgvs(params, runtimeowner.ValidID), Transcripts: runtimeextras.Transcripts(params, namesTranscript), Earlier: runtimeextras.EarlierTranscripts(params, namesTranscript, validID), Threads: runtimereg.ParseCodexThreads(params, namesCodexThread), AgyConversations: runtimeAgyConversations(params), Unlisted: fallbackUnlisted, UnlistedSaid: fallbackSaid}
}
