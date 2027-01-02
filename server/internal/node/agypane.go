package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) agyBindEnv(rootFor func(string) string) panebind.Env {
	return panebind.NewEnv(
		rootFor,
		func(dir, parent string) (bool, map[string]bool) {
			info := n.agyLocal.ParentSubagentsOf(dir, parent)
			return info.HasInvoke, info.Children
		},
		agyBrain,
	)
}

// agyIsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation.
// Callers must NOT hold the node lock (it may probe transcripts on disk).
func (n *Node) agyIsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	return n.agyBindEnv(n.agyRootFor).IsSubagentOfCleared(candidate, cleared)
}

// agyReported is the conversation the pane's agy row has been reported in, by herdr's integration or by Persona's own hook
// (agyhooks.go), "" when the two differ.
func (n *Node) agyReported(a host.Agent) string {
	if a.Agent != agyAgent {
		return ""
	}
	return n.panes.View().AgyReported(panebind.PaneRow(a)).Agreed()
}

// agyToolViewUses adapts the tool-view tracker to the history-page port.
type agyToolViewUses struct{ tv *toolViewTracker }

func (u agyToolViewUses) AttachUses(id string, items []proto.Item, allowBind bool, uses map[string]proto.Item) bool {
	return u.tv.attachWithUses(id, items, allowBind, uses)
}
func (u agyToolViewUses) AttachUsesLazy(id string, items []proto.Item, allowBind bool, uses func() map[string]proto.Item) bool {
	return u.tv.attachWithUsesLazy(id, items, allowBind, uses)
}

// agyConversation resolves the pane's active parent agy conversation while ignoring
// built-in subagent conversation IDs reported via inherited HERDR_PANE_ID hooks (#13336, #32816).
func (n *Node) agyConversation(id, pane string) string {
	row := id
	if id != otherSession(host.Agent{Agent: agyAgent, PaneID: pane}) {
		row = "" // another row than the pane's own does not speak for it
	}
	for range 3 {
		look, known, ok := n.panes.LookAgy(row, pane)
		if !ok || known != "" {
			return known
		}
		next, conversation, retry := agy.JudgePaneLook(n.agyBindEnv(n.agyRootFor), look)
		switch n.settleAgy(id, pane, look, next) {
		case panes.AgyTaken:
			return conversation
		case panes.AgyLeft:
			return ""
		case panes.AgyContested:
			if !retry {
				return ""
			}
		}
	}
	return ""
}

// agyWatch is one watch of an agy pane, or of the one conversation fixedConv, and what it has sent.
type agyWatch struct {
	pane, fixedConv string
	sent            agy.PaneWatchState
}

// agyOpenHistory is a conversation's transcript as one request reads it; root is its brain directory, nil while there
// is none.
type agyOpenHistory struct {
	dir     string
	root    *os.Root
	history agyHistory
	files   *agyPaneFiles
}

// agyOpenConversation reads conversation's history; the caller closes root. previous is the file evidence of its last
// read.
func (n *Node) agyOpenConversation(conversation string, previous *agyPaneFiles) (agyOpenHistory, error) {
	open := agyOpenHistory{dir: n.agyRootFor(conversation), history: agy.StepsHistory(conversation)}
	root, err := agyBrain(open.dir, conversation)
	if err != nil {
		return open, err
	}
	open.root = root
	open.history, open.files, err = n.agyRead(root, filepath.Join(open.dir, conversation), conversation, previous)
	return open, err
}

func (o agyOpenHistory) close() {
	if o.root != nil {
		_ = o.root.Close()
	}
}

// agyShownConversation is the conversation a request on a pane reads now: fixedConv when it names one.
func (n *Node) agyShownConversation(id, pane, fixedConv string) string {
	if fixedConv != "" {
		return fixedConv
	}
	return n.agyConversation(id, pane)
}

func sameAgyFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// agyPageParams names the extracted pager parameters; wire tags stay on the agy record.
type agyPageParams = agy.PanePageParams

func agyLightItems(items []proto.Item) []proto.Item {
	return agy.PaneLightItems(items)
}

func agyIndex(items []proto.Item, seq int) int {
	return panebind.Index(items, seq)
}

func agyAfter(items []proto.Item, seq int) int {
	return panebind.After(items, seq)
}

// agyWrapPanePage assembles the node-owned span payload; user-index replies pass through.
func agyWrapPanePage(page agy.PanePage) any {
	if page.Result != nil {
		return page.Result
	}
	m := map[string]any{"items": page.Items}
	if page.TurnOrigin != nil {
		m["turn_origin"] = page.TurnOrigin
	}
	if page.More != nil {
		m["more"] = *page.More
	}
	if page.HasMore != nil {
		m["has_more"] = *page.HasMore
	}
	if page.MoreAfter != nil {
		m["more_after"] = *page.MoreAfter
	}
	return withSpan(m, page.Span, page.Continues)
}

func agyHistoryPageWith(h agyHistory, p agyPageParams, id string, tv *toolViewTracker) any {
	return agyHistoryPageWithRoot(h, nil, p, id, tv)
}

func agyHistoryPageWithRoot(h agyHistory, root *os.Root, p agyPageParams, id string, tv *toolViewTracker) any {
	page := agy.PaneHistoryPage(agyToolViewUses{tv: tv}, h, root, p, id)
	return agyWrapPanePage(page)
}

// agyEchoBase returns the current agy pane transcript sequence before a send is typed so echo matching only claims
// USER_INPUT records written after this send.
func (n *Node) agyEchoBase(id, pane string) stream.Position {
	conversation := n.agyConversation(id, pane)
	if conversation == "" || n.agyConversation(id, pane) != conversation {
		return stream.TranscriptPosition(0, "")
	}
	open, err := n.agyOpenConversation(conversation, nil)
	defer open.close()
	if err != nil {
		return stream.TranscriptPosition(0, "")
	}
	return stream.TranscriptPosition(open.history.Seq(), open.history.Token())
}

// agyEchoItems matches expected sends against a real agy pane transcript (never placeholder agyNotice items) and
// tags matched lines with their client_msg_id and message source.
func (n *Node) agyEchoItems(id string, items []proto.Item) []proto.Item {
	if !n.echoes.Known(id) || len(items) == 0 {
		return items
	}
	if from, ok := n.echoes.WaitingFrom(id, transcriptindex.EchoInTranscript); ok {
		start := agyAfter(items, from)
		if start < len(items) {
			for _, r := range n.echoes.Match(id, transcriptindex.EchoInTranscript, items[start:]) {
				n.messages().Notify(r)
			}
		}
	}
	return n.echoes.Tag(id, transcriptindex.EchoInTranscript, items)
}

func (n *Node) agySubagentCall(ctx context.Context, method, id string, raw json.RawMessage) (any, error, bool) {
	parent, sub, ok := agysubagent.SplitID(id)
	if !ok {
		return nil, nil, false
	}
	var parentConv string
	if a, live := n.agent(parent); live && a.Agent == agyAgent {
		parentConv = n.agyConversation(parent, a.PaneID)
	} else if conv, isAgy := n.agyAnyConversationID(parent); isAgy {
		parentConv = conv
	} else {
		if method == "session.unwatch" {
			if n.agyPaneWatched(id) {
				n.unwatch(id)
				return runtimeextras.OKResult(nil), nil, true
			}
		}
		return nil, nil, false
	}
	if method == "session.unwatch" {
		n.unwatch(id)
		return runtimeextras.OKResult(nil), nil, true
	}
	switch method {
	case "session.info", proto.MethodSessionSwarm, "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	if parentConv == "" || !n.agyLocal.ParentSubagentsOf(n.agyRootFor(parentConv), parentConv).Children[sub] {
		return nil, &rpc.Error{Code: codeNotFound, Message: "subagent not found"}, true
	}
	if method == proto.MethodSessionSwarm {
		q, err := agyswarm.ParseRPCQuery(raw)
		if err != nil {
			return nil, err, true
		}
		return n.agySwarmBoardFor(nil, id, sub, "", n.agyRootFor(sub), q), nil, true
	}
	if method == "session.info" {
		info := map[string]any{"session_id": id, "agent": agyAgent, "is_subagent": true, "parent_session_id": parent}
		n.describeUnlistedAgySubagent(id, parent, parentConv, sub, info)
		return info, nil, true
	}
	return n.agyServeConversation(ctx, method, id, "", sub, raw)
}

func (n *Node) agyPaneCall(ctx context.Context, method, id, pane string, raw json.RawMessage) (any, error, bool) {
	switch method {
	case "session.unwatch":
		n.unwatch(id)
		return runtimeextras.OKResult(nil), nil, true
	case "session.info":
		return n.agyPaneSessionInfo(id, pane), nil, true
	case proto.MethodSessionSwarm:
		res, err := n.sessionSwarm(ctx, id, raw)
		return res, err, true
	case "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	return n.agyServeConversation(ctx, method, id, pane, "", raw)
}

// agyServeConversation serves one pane RPC (items, one item, image, visualization, watch, navigation and the items
// window) from the conversation the pane shows, or from fixedConv. An answer read from a conversation the pane has left
// meanwhile is not given.
func (n *Node) agyServeConversation(ctx context.Context, method, id, pane, fixedConv string, raw json.RawMessage) (any, error, bool) {
	var p agyPageParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err, true
	}
	if method == "session.watch" {
		n.watchAgy(rpc.ConnContext(ctx), id, pane, fixedConv, p.SinceSeq, p.History)
		return runtimeextras.OKResult(nil), nil, true
	}
	h := agy.PaneNotice(id)
	conversation := n.agyShownConversation(id, pane, fixedConv)
	still := func() bool { return n.agyShownConversation(id, pane, fixedConv) == conversation }
	var open agyOpenHistory
	if conversation != "" {
		var err error
		open, err = n.agyOpenConversation(conversation, nil)
		defer open.close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Antigravity transcript: %w", err), true
		}
		h = open.history
		if err == nil && still() {
			h.SetItems(n.agyEchoItems(id, n.agyEchoItems(agyAgent+"-"+conversation, h.Items())))
		}
		if res, err, found := n.agyServeItem(method, id, p.ItemID, conversation, h, open, still); found {
			return res, err, true
		}
		if !still() {
			h = agy.PaneNotice(id)
		}
	}
	switch method {
	case "session.item":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no " + strings.TrimPrefix(method, "session.")}, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := serveSessionNavigation(ctx, agyNavHistory{h: h}, method, raw)
		return res, err, true
	}
	if method == "session.items" && conversation != "" && p.BeforeSeq == 0 && p.AfterSeq == nil && p.ThroughSeq == 0 && !p.UserInputs && len(h.StepHashes()) > 0 {
		n.agyLocal.RecordWatchBaseline(id, h.Token(), agy.PaneCopyStepHashes(h.StepHashes(), h.Seq()), false)
	}
	return agyHistoryPageWithRoot(h, open.root, p, id, &n.toolViews), nil, true
}

// agyServeItem answers a request for one item, its image or its visualization; found is false when h has none or the
// pane left the conversation.
func (n *Node) agyServeItem(method, id, itemID, conversation string, h agyHistory, open agyOpenHistory, still func() bool) (res any, err error, found bool) {
	switch method {
	case "session.image":
		media, ok := h.Media()[itemID]
		if !ok || !still() {
			return nil, nil, false
		}
		image, err := agytranscript.MediaImage(media, open.root, localpath.OpenNoBlock, localpath.OpenNoBlockInRoot)
		return image, err, still()
	case "session.visualization", "session.item":
	default:
		return nil, nil, false
	}
	at := slices.IndexFunc(h.Items(), func(it proto.Item) bool {
		return it.ID == itemID && (method == "session.item" || it.Visualization != nil)
	})
	if at < 0 {
		return nil, nil, false
	}
	it := h.Items()[at]
	if method == "session.visualization" {
		if !still() {
			return nil, nil, false
		}
		html, err := secgate.ReadAgyBrain(open.dir, conversation, it.Visualization.Path)
		return html, err, still()
	}
	if step, ok := h.Outputs()[it.ID]; ok && open.root != nil {
		if output, err := agyReadFile(open.root, filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")); err == nil {
			it.Text = agyToolOutput(string(output))
		}
	}
	if !still() {
		return nil, nil, false
	}
	one := []proto.Item{it}
	n.toolViews.attachWithUses(id, one, false, nil)
	return one[0], nil, true
}

func (n *Node) agyPaneSessionInfo(id, pane string) map[string]any {
	info := map[string]any{
		"session_id": id, "agent": agyAgent,
		"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0,
		"usage_unknown": true,
	}
	if a, ok := n.agent(id); ok {
		info["cwd"] = a.Cwd
		if a.Title != "" {
			info["title"] = a.Title
		}
	}
	sink := agyInfoSink(info)
	if st, ok := n.state.Get(id); ok {
		agy.ApplyPaneState(sink, st, true)
	}
	if conversation := n.agyConversation(id, pane); conversation != "" {
		if workers, summary := n.agySwarmInfoFor(n.agyRootFor(conversation), conversation); len(workers) > 0 || summary != nil {
			if len(workers) > 0 {
				info["swarm_workers"] = workers
			}
			if summary != nil {
				info["swarm"] = summary
			}
		}
		if runtimeRow, _, ok := n.runtimes.RowOf(agyAgent + "-" + conversation); ok {
			n.resolveAgyContextIn(&runtimeRow, conversation, nil)
			agy.ApplyPaneRuntimeRow(sink, runtimeRow, runtimeRow.ContextBreakdown())
		} else if u, ok := n.agyTranscriptMeta(conversation); ok {
			row := proto.Session{SessionID: id, Model: u.Model()}
			n.setAgyTranscriptContext(&row, u.Usage())
			agy.ApplyPaneTranscriptMeta(sink, u.Model(), u.Compactions(), u.Turns(), u.ContextTokens(), u.OutputTokens(), u.HasUsage(), row.ContextBreakdown())
		}
	}
	m, ok := n.settings.View(id)
	agy.FinalizePaneSessionInfo(
		sink,
		func(fromTranscript string) string { return n.shownModel(id, fromTranscript) },
		agy.SameModel, ok, m.Mode(),
		func(shown, fromTranscript string) string {
			return agy.SwitchOrchShownEffort(m.Agy(), shown, fromTranscript, pendingModelTTL)
		},
		agy.ModelEffort,
	)
	return info
}

// pollAgyPane runs one watch tick: it reads the conversation, sends what the agy owner plans and keeps what was sent.
// The session's push lock is held across the whole tick, so concurrent ticks never interleave on the watch record.
func (n *Node) pollAgyPane(w *stream.Watch[watchCLI]) {
	id := w.ID()
	mu := n.output().Lock(id)
	mu.Lock()
	defer mu.Unlock()
	if w.Context().Err() != nil {
		return
	}
	a := w.Local().agy
	conversation := n.agyShownConversation(id, a.pane, a.fixedConv)
	still := func() bool { return n.agyShownConversation(id, a.pane, a.fixedConv) == conversation }
	h := agy.PaneNotice(id)
	var open agyOpenHistory
	if conversation != "" {
		var previous *agyPaneFiles
		if a.sent.Conversation == conversation {
			previous = a.sent.File
		}
		var err error
		open, err = n.agyOpenConversation(conversation, previous)
		defer open.close()
		if err != nil && (!errors.Is(err, os.ErrNotExist) || previous != nil) {
			return
		}
		if h = open.history; h.Token() == "" || !still() {
			return
		}
		h.SetItems(n.agyEchoItems(id, n.agyEchoItems(agyAgent+"-"+conversation, h.Items())))
	}
	baseline, known := n.agyLocal.WatchBaselineFor(id)
	plan := agy.PlanWatchTick(h, conversation, a.sent, baseline, known)
	a.sent = plan.Start()
	for batch := range plan.Batches() {
		if !still() || n.pushAgyItems(w.Context(), id, h, open.root, batch) != nil {
			return
		}
		a.sent = batch.Next()
	}
	a.sent = plan.Done(a.sent, conversation, open.files)
	if len(a.sent.StepHashes) > 0 {
		n.agyLocal.RecordWatchBaseline(id, h.Token(), a.sent.StepHashes, true)
	}
}

// pushAgyItems sends one batch of a watch to the hub, with its tool views; without a hub it is dropped.
func (n *Node) pushAgyItems(ctx context.Context, id string, h agyHistory, root *os.Root, batch agy.PaneWatchBatch) error {
	if n.peer == nil {
		return nil
	}
	items := batch.Items()
	agy.PaneHistoryWithOutputFullSizes(h, root, items)
	n.toolViews.attachWithUsesLazy(id, items, true, func() map[string]proto.Item { return agy.PaneHistoryToolUses(h) })
	return n.peer.NotifyContext(ctx, "session.items", withSpan(map[string]any{"session_id": id, "items": nodekit.NonNilItems(items)}, batch.Span(), true))
}

// agyCLI is the Antigravity CLI: a pane Herdr drives, or a row its companion lists.
type agyCLI struct{ plainCLI }

// live looks up the conversation the pane shows before the list builds its first row: a row the companion lists for it,
// and every row after the panes', goes by it.
func (c agyCLI) live(r *listedPane) liveRow {
	row := &agyPaneRow{listedPane: r, conversation: c.n.agyConversation(r.id, r.a.PaneID)}
	if row.conversation != "" {
		if !agyStopped(r.a.AgentStatus) {
			row.runtimeID = cmp.Or(c.n.agyPrefixForRoot(c.n.agyRootKnownFor(row.conversation)), agyAgent+"-") + row.conversation
		}
	}
	return row
}

func (agyCLI) restored(s *proto.Session, st record.View) {
	if strings.HasPrefix(st.Launcher(), agyProfilePrefix) {
		s.SetQuotaScope(proto.AgyAccountScope(st.Launcher(), ""))
	}
}

func (c agyCLI) runtimeMode(s *proto.Session) {
	saved := c.n.agyRuntimeMode(s.SessionID)
	if runtimeextras.AgyLiveAutoFallback(s.PermissionMode, saved) {
		s.AutoDegraded = true
	}
	s.PermissionMode = runtimeextras.AgyShownMode(s.PermissionMode, saved)
}

// fillWindow reads this Antigravity conversation's own usage metadata; it never falls back to a managed launcher.
func (c agyCLI) fillWindow(s *proto.Session, pass *agyRound) {
	c.n.resolveAgyContextWindowIn(s, pass)
}

func (c agyCLI) runtimeRow(s *proto.Session, rows []proto.Session, remote, assistant bool, now time.Time, pass *listRound) {
	n, facts := c.n, pass.agyFacts()
	h := n.runtimes.OwnerOf(s.SessionID)
	localAgy := localAgyCompactionRuntime(h)
	if localAgy {
		n.rememberAgyRoot(h.AgyDataDir())
	}
	if !s.IsSubagent {
		n.refreshAgyCompactions(s.SessionID, assistant, facts)
	}
	n.resolveAgyContextWindowIn(s, facts)
	if !remote && (s.SourceInstanceID == agyRuntimeID || localAgy) {
		agy.NewBackgroundTasks(s.Background, s.BackgroundEnded()).Apply(s)
		conversation, ok := "", false
		if localAgy {
			conversation, _, ok = n.agyRuntimeConversation(h, s.SessionID)
		} else {
			conversation, ok = agy.CompactionConversationID(s.SessionID, validID)
		}
		if ok {
			n.agyRuntimeTaskLogs(s, conversation, facts)
			if u, readable := n.agyTranscriptMetaForList(conversation, facts); readable {
				if u.Turn().Activity() != "" && !n.liveBook.AgyOff() {
					n.applyAgyActivity(s, u.Turn())
				}
				if len(s.Subagents) == 0 && len(u.Subagents().Subagents()) > 0 {
					s.Subagents = agysubagent.ApplyRuntime(s.SessionID, s.SourceInstanceID, n.agyRuntimeSubagentStopped(s, conversation), u.Subagents(), rows, func(subID string) (agysubagent.ChildMeta, bool) {
						child, ok := n.agyTranscriptMetaForList(subID, facts)
						if !ok {
							return agysubagent.ChildMeta{}, false
						}
						return agysubagent.ChildMetaFromUsage(child.Usage()), true
					}, now)
				}
			}
		}
	}
}

func (c agyCLI) contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string) {
	if !detail && len(s.ContextBreakdown().MCPServers) > 0 {
		return
	}
	conv, _, _ := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
	if detail {
		conv = cmp.Or(conv, c.n.AgyHandoffConversation(s.SessionID))
		transcriptPath = c.n.agyTranscriptFilePath(conv)
	}
	return c.n.agyRootKnownFor(conv), transcriptPath, nil, nil
}

// runtimeCLI is cli for s, a row a runtime lists. A row of the Antigravity app is known by its ids: its companion can be
// started under any name.
func (n *Node) runtimeCLI(s *proto.Session) cliSource {
	if isAgyDesktopRow(*s) {
		return agyDesktopCLI{n.cli(s.Agent), n}
	}
	return n.cli(s.Agent)
}

// agyDesktopCLI completes a row of the Antigravity app; the rest is its CLI's.
type agyDesktopCLI struct {
	cliSource
	n *Node
}

func (c agyDesktopCLI) runtimeRow(s *proto.Session, rows []proto.Session, _, _ bool, _ time.Time, _ *listRound) {
	c.n.enrichAgyDesktopSession(s, rows)
}

// agyPanes is what the agy panes among rows tell the rest of the list: by row id, the conversation each shows and its
// companion's row id while it has not stopped; and the panes there are, with the busy ones.
func agyPanes(rows []*listedPane) (conversations, runtimeIDs map[string]string, live, busy map[string]bool) {
	conversations, runtimeIDs, live, busy = map[string]string{}, map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		p, ok := r.steps.(*agyPaneRow)
		if !ok {
			continue
		}
		if live[p.a.PaneID] = true; p.busy {
			busy[p.a.PaneID] = true
		}
		if p.conversation != "" {
			conversations[p.id] = p.conversation
		}
		if p.runtimeID != "" {
			runtimeIDs[p.id] = p.runtimeID
		}
	}
	return conversations, runtimeIDs, live, busy
}

// finishAgyRows completes the agy rows of the merged list.
func (n *Node) finishAgyRows(list []proto.Session, conversations, runtimeIDs map[string]string, now time.Time, pass *listRound) {
	n.nameAgyAliases(list, conversations)     // the ids an agy conversation went by, on the row listing it (panes.go)
	n.markAgyStopped(list, runtimeIDs)        // and one the user closed, stopped by them (agystopped.go)
	n.markAgyExitedIn(list, pass)             // and one whose agy CLI exited outside Persona, offline (agyexited.go)
	n.listAgySwarms(list, conversations, now) // a Swarm's working workers, its coordinator's background work (agyswarm.go)
	agy.MarkScheduledBackgroundWaits(list, now)
}

// agyPaneRow is the row of a live agy pane: the conversation it shows, "" while not known, and the row the companion
// lists for it, "" when the pane has stopped.
type agyPaneRow struct {
	*listedPane
	conversation, runtimeID string
	busy                    bool
}

func (r *agyPaneRow) merge() {
	n, s, now, facts := r.n, &r.s, r.now, r.pass.agyFacts()
	if caps := r.drivenByHost(); caps != nil {
		caps.QueueEdit, caps.QueueSendNow = proto.Bool(false), proto.Bool(true)
	}
	preview, compAt, listed := r.mergeCompanion()
	if s.Capabilities != nil && s.Capabilities.Send {
		if h, _ := n.runtimes.AgyPaneRenameConn(r.conversation, n.agyRootKnownFor(r.conversation), n.agyDataRoot()); h != nil {
			s.Capabilities.Rename = proto.Bool(true)
		}
	}
	u, readable := n.agyTranscriptMetaForList(r.conversation, facts)
	if readable {
		// A turn that ended with nothing after its input: the error agy showed only on its screen
		// (agyscreenerror.go), read once for that input.
		turn := u.Turn()
		n.agyReadScreenError(r.id, r.a.PaneID, r.conversation, s.Status, turn, u.CompleteRead(), now)
		turn, screenErrs := n.agyTurnScreenError(r.conversation, turn)
		u.SetTurn(turn)
		// Rev changes whenever the transcript does (its size): the apps pull new items from the light revs event, which
		// carries only changed rows (proto.Session.Rev, revsChanged). A pane whose transcript is not on this computer
		// yet keeps Rev 0 until the file appears; an error read off the screen adds one.
		if s.Rev == 0 && u.Size() > 0 {
			s.Rev = u.Size() + screenErrs
		}
		transcriptAt := turn.LastTextAt()
		if transcriptAt.IsZero() {
			transcriptAt = u.ModTime()
		}
		if turn.LastText() != "" && preview.Text() != "" && preview.At().After(transcriptAt) {
			turn.SetLastText(preview.Text())
			u.SetTurn(turn)
		}
		n.applyAgyTurnEvidence(s, r.conversation, turn)
		if subs := u.Subagents().Subagents(); len(subs) > 0 {
			s.Subagents = agysubagent.Apply(s.SessionID, agyStopped(s.Status), subs, now)
		}
		s.Plan = agyplan.Fresher(s.Plan, u.Plan())
	} else if s.LastText == "" && preview.Text() != "" && n.agyConversation(r.id, r.a.PaneID) == r.conversation {
		s.LastText = preview.Text()
	}
	if listed {
		agy.MergeNewerBackground(s, compAt, u.ModTime(), u.Background())
		n.agyRuntimeTaskLogs(s, r.conversation, facts)
		n.resolveAgyContextIn(s, r.conversation, facts)
	} else {
		n.mergeAgyTranscriptIn(s, r.conversation, facts)
	}
	n.agyPaneControls(s, r.id)
	s.AutoDegraded = s.PermissionMode == proto.ModeBypass && n.autoDegradedOf(s.SessionID)
	n.agyPaneTitleIn(s, r.conversation, facts) // its conversation's title, not the terminal's (agytitle.go)
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		r.busy = true
		s.SetQueue(n.agyQueuedFor(r.id, r.a.PaneID), 0)
	} else {
		n.agyQueues.Clear(r.id, r.a.PaneID)
	}
	r.introducedAs(cmp.Or(r.conversation, r.id))
}

// mergeCompanion fills the row with what the companion lists for the same conversation, whose own row goes.
func (r *agyPaneRow) mergeCompanion() (preview agyPreview, updatedAt time.Time, listed bool) {
	if r.runtimeID == "" {
		return preview, time.Time{}, false
	}
	r.covers = r.runtimeID
	row, preview, listed := r.n.runtimes.AgyPaneRuntimeRow(r.runtimeID)
	if !listed {
		return agyPreview{}, time.Time{}, false
	}
	agy.FillFromCompanion(&r.s, &row)
	return preview, row.UpdatedAt, true
}

func (r *agyPaneRow) decorated() {
	if r.conversation != "" || r.s.TitleManual {
		r.n.syncAgyHerdrTitle(r.id, r.a.PaneID, r.conversation, r.s)
	}
}

// nameAgyAliases names on list rows the other ids their agy conversations go by.
func (n *Node) nameAgyAliases(list []proto.Session, panes map[string]string) {
	earlier := n.rememberAgyPanes(panes, time.Now())
	panebind.ApplyConversationAliases(list, panes, earlier, agyAgent, panebind.DefaultAliasesLimit)
}
