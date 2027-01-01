package node

import (
	"context"
	"time"

	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/transcript"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Cards and receipts can be read between two full session inventories. Use the
// same directory and ownership rules on the row at the point of publication.
func (n *Node) nativeQuestionVisible(row proto.Session, own func() ownPersona) bool {
	if n.state != nil && (row.Cwd == "" || row.PaneID == "") {
		if st, ok := n.state.PersonaStart(row.SessionID); ok {
			n.restoreSessionCwd(&row, st)
		}
	}
	return row.SessionID != "" && n.sessionSourceVisible(&row, own) && !n.listBlockedIn(row.SessionID, row.Cwd, nil)
}

func (n *Node) composer() codexdialog.Composer {
	return codexdialog.Composer{Text: terminalText{}, IO: terminalPaneHost{n}, Input: n.composerInput, DialogMessage: termflow.DialogMessage, DeliveryRefusal: termflow.Botmux(botmuxRejection).Refusal}
}

func (n *Node) codexQuestions() codexdialog.Questions {
	return codexdialog.Questions{
		Composer: n.composer(),
		Book:     &n.questionBook,
		Panes:    &n.panes,
		Tracker:  &n.codexPanes,
		Pool:     n.codexPool,
		Peer:     n.peer,
		Exec:     n.execution(),
		Main:     n,
		Rows:     questionRows{terminalPaneHost{n}, n.identityReader(), handoffCatalog{n}},
		Feed:     n,
	}
}

func (n *Node) answerInteraction(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution, waitUntilIdle, allowNative bool) error {
	switch codexask.IDRoute(id, outsideAskPrefix, runtimeowner.InputPrefix, proto.CommandInputPrefix, cursor.ECursorApprovalPrefix) {
	case codexask.RouteOutside:
		if !createdAt.IsZero() {
			found := false
			for _, ix := range n.outsideAskCards() {
				if ix.ID == id && ix.CreatedAt.Equal(createdAt) {
					found = true
					break
				}
			}
			if !found {
				return sessionexec.Refusal(screen.PromptChanged, outsideAskGone, nil)
			}
		}
		if waitUntilIdle && allowNative && !r.Dismiss && !r.Cancel && r.Action != "interrupt_and_deliver" {
			return codexask.AnswerWaiting("This Claude question has no confirmed hook response channel; sending through its inbox would interrupt the turn.", "claude_hook_unavailable")
		}
		return n.outsideAnswer(ctx, session, id, r) // a Claude session's question outside Persona's terminals
	case codexask.RouteRuntimeInput:
		return n.runtimeInputAnswer(ctx, session, id, r)
	case codexask.RouteCommandInput:
		return n.commandInputAnswer(ctx, session, id, r) // a command waiting for input in an agy pane
	case codexask.RouteCursor:
		return n.cursorAnswer(ctx, session, id, createdAt, r) // an approval box in a Cursor pane (cursorask.go)
	}
	return n.codexQuestions().Deliver(ctx, session, id, createdAt, r, waitUntilIdle, allowNative)
}

func (n *Node) OtherCards(ctx context.Context) (cards []proto.Interaction) {
	cards = append(cards, n.outsideAskCards()...)
	cards = append(cards, n.commandInputCards(ctx)...)
	cards = append(cards, n.cursorApprovalCards(ctx)...)
	cards = append(cards, n.runtimes.InputCards()...)
	return cards
}

func (n *Node) RefreshOutside(ctx context.Context) {
	n.inventory.BumpGeneration(&n.outsideListGen)
	n.flushOutsideSessions(ctx)
}

func (n *Node) MainQuestions(only string) map[string]codexdialog.MainConnection {
	out := map[string]codexdialog.MainConnection{}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, p := range n.processes.Active() {
		if only == "" || only == id {
			if c := p.MainCodexQuestions(); c != nil {
				out[id] = mainConversation{c, n}
			}
		}
	}
	return out
}

func (n *Node) CurrentMain(id string) codexdialog.MainConnection {
	n.mu.Lock()
	defer n.mu.Unlock()
	if c := n.processes.Session(id).MainCodexQuestions(); c != nil {
		return mainConversation{c, n}
	}
	return nil
}

type mainConversation struct {
	*nodeassistant.CodexConn
	node *Node
}

func (c mainConversation) Cwd() string { return c.Process().StartedWith().Cwd }
func (c mainConversation) Busy() bool {
	return c.HasWaitingAsks() || c.Process().CompactionInProgress()
}
func (c mainConversation) Live() bool {
	return c.node.checkLiveAssistantDir(nodeassistant.RefTo(c.Process())) == nil
}
func (mainConversation) Question(ask transcript.CodexAsk, id, cwd string, now time.Time) (proto.Interaction, bool) {
	return nodeassistant.MainCodexQuestion(ask, id, cwd, now)
}
func (mainConversation) Deliver(ctx context.Context, ix proto.Interaction, r proto.Resolution, poll time.Duration, read func(func(*transcript.CodexAsks)) bool, send func(context.Context, string) error) error {
	return nodeassistant.DeliverMainCodexReply(ctx, ix, r, poll, read, send)
}

func (n *Node) MainTitle(id, cwd string) string { return n.assistantTitle(id, cwd) }
func (n *Node) MainPath(id string) string       { return n.ownTranscriptPath(id) }
func (n *Node) MainSteerBlocked(id string) bool { return n.steerBlocked(id) }
func (c mainConversation) Send(ctx context.Context, session, msg string) error {
	n := c.node
	target, _, err := n.resolveAssistant(ctx, session, n.assistantInput(time.Time{}))
	if err != nil {
		return err
	}
	target.WentOnWith(session, c.Process())
	target.AnswersCodex(assistantCodexSend{n}, sessionexec.SendTrace(ctx), sessionassistant.QueuesExplicitly(ctx))
	_, err = target.Send(ctx, target.Binding(), agentexec.SendRequest{Delivery: agentexec.Delivery{Text: msg}})
	return err
}

type questionRows struct {
	terminalPaneHost
	codexterminal.Identity
	handoffCatalog
}

func (p questionRows) Visibility() func(proto.Session) bool {
	own := p.terminalPaneHost.n.lazyOwnPersona()
	return func(row proto.Session) bool { return p.terminalPaneHost.n.nativeQuestionVisible(row, own) }
}

func (p questionRows) Conversation(id, kind string) (string, string) {
	if kind == traexAgent {
		return p.terminalPaneHost.n.traexPath(id), p.terminalPaneHost.n.traexTitle(id)
	}
	path := p.Path(id)
	title, _ := p.TitleIn(id, nil)
	return path, title
}

func (p questionRows) ReportedCwd(ctx context.Context, id string, a host.Agent) string {
	return p.terminalPaneHost.n.reportedAgentCwd(ctx, id, a)
}

func (p questionRows) HistoryFile(src codexdaemon.Source) string {
	return p.terminalPaneHost.n.codexAppHistoryFile(src)
}

func (p questionRows) CompactBusy(id string) (bool, bool) {
	return p.terminalPaneHost.n.compactBusy(id)
}

func (p questionRows) Chat(src codexdaemon.Source) bool { return (*codexRound)(nil).Chat(src) }
func (p terminalPaneHost) PlainScreen(pane string) bool { return p.n.plainScreen(pane) }
func (p terminalPaneHost) ReadPaneANSI(ctx context.Context, pane, source string, lines int) (string, error) {
	return p.n.ReadPaneANSI(ctx, pane, source, lines)
}

func (p terminalPaneHost) SendText(ctx context.Context, pane, text string) error {
	return p.n.paneIO().SendText(ctx, pane, text)
}

func (p terminalPaneHost) SendKeys(ctx context.Context, pane string, keys ...string) error {
	return p.n.paneIO().SendKeys(ctx, pane, keys...)
}

func (p terminalPaneHost) CanTypeText(pane string) bool { return p.n.paneIO().CanTypeText(pane) }
func (p terminalPaneHost) HostPrompt(ctx context.Context, pane, text string) error {
	return p.n.paneIO().HostPrompt(ctx, pane, text)
}

func (p terminalPaneHost) RefreshFinishedHerdrPane(pane string) { p.n.RefreshPaneAfterExit(pane, true) }

type terminalText struct{}

func (terminalText) Inert(s string) string   { return inertControls(s) }
func (terminalText) Command(s string) string { return unwrapShell(s) }

type approvalFacts struct {
	*codexdialog.Cards
	terminalText
}

func (approvalFacts) PlanID(session, item string) string {
	return codexInteractionID(session, "plan", item, "", "")
}

func questionCards(hold time.Duration) codexdialog.Cards {
	return codexdialog.NewCards(hold, codexask.NewTailFS(time.Now, fileinfo.ChangeTime, nodekit.SettledFileInfo))
}
