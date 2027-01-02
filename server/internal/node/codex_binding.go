package node

import (
	"context"
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

type appServerWire struct{}

func (appServerWire) Open(ended <-chan struct{}, write func([]byte) error, notify func(agentexec.CodexMessage)) codexdaemon.Wire {
	return nodeassistant.NewCodexWire(ended, write, notify)
}

func (n *Node) SessionBlocked(name string) bool { return n.herdrSessionBlocked(name) }
func (n *Node) ObservedPane(pane, session string) string {
	if n.hosts == nil {
		return pane
	}
	return n.herdrPaneIn(pane, session)
}
func (n *Node) OtherTranscripts() []string  { return n.globProjects("*", "*.jsonl") }
func (n *Node) ProbeDir(path string) bool   { return launchers.IsCheckDir(path) }
func (n *Node) ProcessStart(pid int) string { return procStartMarkOf(pid) }
func (n *Node) KeepThread(id, session string) bool {
	if n.isAssistantSession(id) || n.listPolicy.KeepHas(id) {
		return true
	}
	n.noteHerdrSessionID(id, session)
	return false
}

func (n *Node) AllowsTranscript(path string) bool { return n.scopedTranscript(path) }
func (n *Node) SameHome(home string) bool {
	return nodeassistant.SameScopePath(home, n.sessionScope.codex)
}
func (n *Node) Take(ctx context.Context, id string) (func(), error) {
	return n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
}
func (n *Node) Restrictions(ctx context.Context, id string) (bool, bool) {
	_, a2a := termflow.RelayWake(ctx)
	return a2a, n.SteerBlocked(id)
}
func (n *Node) MachineID() string                     { n.mu.Lock(); defer n.mu.Unlock(); return n.machineID }
func (n *Node) Origin(id string) string               { return n.assistantOrigin(id) }
func (n *Node) AfterPlan(id string) string            { return n.planThen(id) }
func (n *Node) AwaitLoaded(ctx context.Context) error { return n.awaitStateLoaded(ctx) }
func (n *Node) SwitchRefusal(id string) error         { return n.switching().Refusal(id) }
func (n *Node) DropNative(id string)                  { n.listPolicy.Suggestions().DropNative(id) }
func (n *Node) Sample(id string, wire codexdaemon.SampleWire, thread, turn string, unsupported func(), idle func() bool) {
	n.listPolicy.Suggestions().StartCodexSample(id, wire, thread, turn, unsupported, idle, n)
}
func (n *Node) Soon() { n.notifySessionsSoon() }

var desktopCatalog = codexdesktop.NewCatalog(func(ctx context.Context, home string) (map[string]agentexec.CodexModelEfforts, error) {
	return codexdesktop.ReadAppModels(ctx, home, codexAppCLI)
})

func desktopObservation(m metadata.Meta, src codexdaemon.Source, pass *codexRound) codexdesktop.Observation {
	app := pass.rolloutFacts().appThreads(src.Home())[src.Thread()]
	return codexdesktop.Observe(m.Tail().Model, m.Tail().Effort, app.Model, app.Effort, m.Tail().ModelAt, m.Tail().EffortAt)
}
func (n *Node) Observation(id string, src codexdesktop.Source) codexdesktop.Observation {
	m := n.metaOf(id)
	app := codexAppThreads(src.Home())[src.Thread()]
	return codexdesktop.Observe(m.Tail().Model, m.Tail().Effort, app.Model, app.Effort, m.Tail().ModelAt, m.Tail().EffortAt)
}
func (n *Node) Saved(ctx context.Context, home, thread string) (string, string, bool, error) {
	rows, err := readCodexThreads(ctx, codexAppDBPath(home), "archived = 0 AND id = '"+thread+"'")
	saved, ok := rows[thread]
	return saved.Model, saved.Effort, ok, err
}

func (n *Node) Participants(id string) (assistant, guest bool) {
	assistant = n.isAssistantSession(id)
	if !assistant {
		guest, _, _, _, _ = n.guests(nil).Resolve(id, "")
	}
	return
}
func (n *Node) PrepareImages(text string, images []proto.Image) (string, []string, error) {
	paths, err := n.SaveImages(images)
	if err != nil {
		return "", nil, err
	}
	return n.attachOriginalImageNotes(text, images), paths, nil
}

func (n *Node) Invalidate(home string) { invalidateCodexPaginated(home) }
func (n *Node) Selection(id string) (string, string) {
	m := n.metaOf(id)
	return m.Tail().Model, m.Tail().Effort
}
func (n *Node) Current(path string, st os.FileInfo) (string, string) {
	m := n.metadata().Fresh(path, st)
	return m.Tail().Model, m.Tail().Effort
}
func (n *Node) Reload(id string) {
	if f, err := n.files().Open(id); err == nil {
		n.output().Refresh(id, f)
	}
}

func (appServerWire) Rejection(err error) (string, bool) {
	if e, ok := errors.AsType[*nodekit.CodexError](err); ok {
		return e.Message, true
	}
	return "", false
}

func (*Node) RelayID(ctx context.Context) assistantwire.RelayOnceID {
	return runtimeextras.OnceIDFrom(ctx)
}
