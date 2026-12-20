package node

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// cdxDriverStore keeps one engine Driver per live Node without touching
// node.go. Entries live for the process lifetime; Nodes are long-lived and
// white-box tests create only a bounded number.
var cdxDriverStore sync.Map // map[*Node]*codexdesktop.Driver

// cdxDriver returns the engine driver bound to this Node's collaborators.
func (n *Node) cdxDriver() *codexdesktop.Driver {
	if v, ok := cdxDriverStore.Load(n); ok {
		return v.(*codexdesktop.Driver)
	}
	h := &codexDesktopHost{n: n}
	d := codexdesktop.NewDriver(codexdesktop.NewDeps(
		h, &n.mu, n.home,
		&cdxQueueCache{n: n},
		&cdxWithdrawals{w: &n.codexWithdrawals},
		&cdxEchoLog{l: &n.echoes},
		&cdxCardStore{n: n},
		&cdxRegistry{r: n.codices},
		&cdxState{s: n.state},
	))
	actual, _ := cdxDriverStore.LoadOrStore(n, d)
	return actual.(*codexdesktop.Driver)
}

// installCdxSeams redirects the engine's node-bound leaf seams at the node
// implementations. Closures dereference the node package vars at call time so
// post-install test reassignment is observed.
func init() {
	codexdesktop.QuerySQLite = querySQLite
	codexdesktop.CodexSQLiteStamp = codexSQLiteStamp
	codexdesktop.CodexRolloutReader = codexRolloutReader
	codexdesktop.StartCodexStdio = func(ctx context.Context, cli, home, dir string) (*codexdesktop.CodexStdio, error) {
		s, err := startCodexStdio(ctx, cli, home, dir)
		if err != nil || s == nil {
			return nil, err
		}
		return codexdesktop.NewCodexStdio(func(ctx context.Context, method string, params, out any) error {
			return cdxRPCError(s.call(ctx, method, params, out))
		}, s.close), nil
	}
	codexdesktop.CodexAppCLI = func() (string, error) { return codexAppCLI() }
	codexdesktop.BundledCodexCLIs = func() []string { return bundledCodexCLIs() }
	codexdesktop.ReadCodexHomeModelEfforts = func(home string) (map[string]codexdesktop.CodexModelEfforts, bool) {
		raw, ok := readCodexHomeModelEfforts(home)
		if !ok {
			return nil, false
		}
		out := make(map[string]codexdesktop.CodexModelEfforts, len(raw))
		for model, e := range raw {
			out[model] = codexdesktop.NewCodexModelEfforts(e.levels, e.def, e.tiers)
		}
		return out, true
	}
	codexdesktop.CodexAppThreads = func(home string) map[string]codexdesktop.AppThread {
		return mapCdxAppThreads(codexAppThreads(home))
	}
	codexdesktop.CodexAppThreadOf = func(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexAppThreadOf(toNodeSource(src)))
	}
	codexdesktop.CodexAppThreadOfIn = func(src codexdesktop.Source, pass *codexdesktop.CodexListPass) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexAppThreadOfIn(toNodeSource(src), cdxNodePass(pass)))
	}
	codexdesktop.CodexPaginatedThreadOf = func(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexPaginatedThreadOf(toNodeSource(src)))
	}
	codexdesktop.CodexDesktopProjectSnapshot = codexDesktopProjectSnapshot
	codexdesktop.ScanCodexProcesses = func() []codexdesktop.Process {
		return mapCdxProcesses(scanCodexProcesses())
	}
	codexdesktop.ProcessExecPath = processExecPath
	codexdesktop.PrepareDesktopChild = prepareDesktopChild
	codexdesktop.KillGroupOnCancel = killGroupOnCancel
	codexdesktop.CodexStartProgram = codexStartProgram
	codexdesktop.AgentExecutableOnDisk = agentExecutableOnDisk
	codexdesktop.DesktopSeedEnv = desktopSeedEnv
	codexdesktop.WithoutGoneRollout = func(src codexdesktop.Source, pass *codexdesktop.CodexListPass) codexdesktop.Source {
		return toCdxSource(withoutGoneRollout(toNodeSource(src), cdxNodePass(pass)))
	}
	codexdesktop.InterruptForSteer = interruptForSteer

	// Test-overridable node platform/package vars, dereferenced at call time.
	codexdesktop.CodexDesktopQueueCLI = func(home string) string { return codexDesktopQueueCLI(home) }
	codexdesktop.OpenCodexThread = func(thread string) error { return openCodexThread(thread) }
	codexdesktop.CodexDesktopLoadWaitFor = func() time.Duration { return codexDesktopLoadWait }
	codexdesktop.OpenCodexQueueThread = func(ctx context.Context, cli string, src codexdesktop.Source) error {
		return openCodexQueueThread(ctx, cli, toNodeSource(src))
	}
	codexdesktop.CodexQueueDesktopWriter = func(ctx context.Context, app string, src codexdesktop.Source) bool {
		return codexQueueDesktopWriter(ctx, app, toNodeSource(src))
	}
	codexdesktop.CodexHistoryLastTurn = func(ctx context.Context, src codexdesktop.Source) (string, string, bool) {
		return codexHistoryLastTurn(ctx, toNodeSource(src))
	}
	codexdesktop.CodexNativeQueueQuery = func(ctx context.Context, db, q string, into any) error {
		return codexNativeQueueQuery(ctx, db, q, into)
	}
	codexdesktop.CodexOriginOpen = func(path string) (*os.File, error) { return codexOriginOpen(path) }
	codexdesktop.SessionRouteFrom = sessionRouteFrom
	codexdesktop.ChatEligible = func(src codexdesktop.Source) bool {
		return codexDesktopChat(toNodeSource(src))
	}
}

// ---- conversion helpers ----

func toCdxSource(s codexSource) codexdesktop.Source {
	return codexdesktop.NewSource(s.home, s.thread, s.path)
}

func toNodeSource(s codexdesktop.Source) codexSource {
	return codexSource{home: s.Home(), thread: s.Thread(), path: s.Path()}
}

func cdxQuickMeta(m quickMeta) codexdesktop.QuickMeta {
	return codexdesktop.NewQuickMeta(m.model, m.effort, m.modelAt, m.effortAt, m.turnOpen, m.turnClosed)
}

// cdxTurnInputsFromMaps adapts the node white-box map input shape (text /
// localImage elements) to the engine's typed TurnInput slice. The engine package
// stays free of map[string]any; the map reading lives at this node boundary.
func cdxTurnInputsFromMaps(in []map[string]any) []codexdesktop.TurnInput {
	out := make([]codexdesktop.TurnInput, 0, len(in))
	for _, item := range in {
		switch item["type"] {
		case "text":
			text, _ := item["text"].(string)
			out = append(out, codexdesktop.NewTextTurnInput(text))
		case "localImage":
			path, _ := item["path"].(string)
			out = append(out, codexdesktop.NewImageTurnInput(path))
		}
	}
	return out
}

func mapCdxAppThread(t codexAppThread, ok bool) (codexdesktop.AppThread, bool) {
	if !ok {
		return codexdesktop.AppThread{}, false
	}
	return codexdesktop.NewAppThread(t.ID, t.RolloutPath, t.Title, t.Cwd, t.Source, t.Originator,
		t.UpdatedAtMs, t.AttachedParent, t.ThreadSource, t.Paginated, t.Model, t.Effort), true
}

func mapCdxAppThreads(in map[string]codexAppThread) map[string]codexdesktop.AppThread {
	out := make(map[string]codexdesktop.AppThread, len(in))
	for id, t := range in {
		out[id], _ = mapCdxAppThread(t, true)
	}
	return out
}

func mapCdxProcesses(in []codexProcess) []codexdesktop.Process {
	out := make([]codexdesktop.Process, 0, len(in))
	for _, p := range in {
		out = append(out, codexdesktop.NewProcess(p.pid, p.home, p.desktop, p.endpoint))
	}
	return out
}

func toCdxCard(c *codexCard) codexdesktop.QuestionCard {
	var src codexdesktop.Source
	if c.desktop != nil {
		src = toCdxSource(*c.desktop)
	}
	var callID string
	var at time.Time
	var questions []codexdesktop.Question
	if c.ask != nil {
		callID = c.ask.CallID
		at = c.ask.At
		for _, q := range c.ask.Questions {
			questions = append(questions, codexdesktop.NewQuestion(q.Index, q.Question))
		}
	}
	return *codexdesktop.NewQuestionCard(src, c.ix.ID, c.ix.CreatedAt, c.ix.QuestionSourceUnavailable,
		callID, at, questions)
}

// ---- Host implementation ----

type codexDesktopHost struct{ n *Node }

func (h *codexDesktopHost) Logf(format string, args ...any) { h.n.logf(format, args...) }
func (h *codexDesktopHost) NotifyCodex()                    { h.n.notifyCodex() }
func (h *codexDesktopHost) NotifySessionsSoon()             { _ = h.n.notifySessionsSoon() }

func (h *codexDesktopHost) NotifyEcho(sessionID, clientID string, rec codexdesktop.EchoRecord) {
	// Re-fetch the full node record so the hub notification keeps the text and
	// identity the narrow engine DTO does not carry.
	if r, ok := h.n.echoes.record(sessionID, clientID); ok {
		h.n.notifyEcho(r)
		return
	}
	h.n.notifyEcho(echoRecord{
		SessionID:   sessionID,
		ClientMsgID: clientID,
		Line:        rec.Line(),
		Withdrawn:   rec.Withdrawn(),
	})
}

func (h *codexDesktopHost) Owner(id string) (codexdesktop.Remote, codexdesktop.ThreadInfo, error) {
	c, t, err := h.n.codexOwner(id)
	if err != nil {
		return nil, codexdesktop.ThreadInfo{}, cdxOwnerErr(err)
	}
	return newCdxRemote(c), cdxThreadInfo(t), nil
}

func (h *codexDesktopHost) OwnerCtx(ctx context.Context, id string) (codexdesktop.Remote, codexdesktop.ThreadInfo, error) {
	c, t, err := h.n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, codexdesktop.ThreadInfo{}, cdxOwnerErr(err)
	}
	return newCdxRemote(c), cdxThreadInfo(t), nil
}

// cdxOwnerErr maps the node no-owner sentinel to the engine's distinct sentinel
// so the Driver's errors.Is checks classify it correctly across the bridge.
func cdxOwnerErr(err error) error {
	if errors.Is(err, errCodexNoOwner) {
		return codexdesktop.ErrNoOwner
	}
	return err
}

func cdxThreadInfo(t remoteThread) codexdesktop.ThreadInfo {
	return codexdesktop.NewThreadInfo(t.id, t.parent, t.status, t.turn, t.ended, t.interrupted)
}

func (h *codexDesktopHost) InputTurn(ctx context.Context, id string) (func(), error) {
	return h.n.inputTurn(ctx, id)
}

func (h *codexDesktopHost) PaneForRoute(id string, route proto.SessionRouteRef) (string, error) {
	return h.n.paneForRoute(id, route)
}

func (h *codexDesktopHost) LastCodexRow(id string) (proto.Session, bool) {
	return h.n.lastCodexRow(id)
}

func (h *codexDesktopHost) MetaOf(id string) codexdesktop.QuickMeta {
	m := h.n.metaOf(id)
	return codexdesktop.NewQuickMeta(m.model, m.effort, m.modelAt, m.effortAt, m.turnOpen, m.turnClosed)
}

func (h *codexDesktopHost) CodexHome() string { return h.n.codexHome() }
func (h *codexDesktopHost) CodexPublicID(home, raw string) string {
	return h.n.codexPublicID(home, raw)
}
func (h *codexDesktopHost) CodexBlocked(id string) bool { return h.n.codexBlocked(id) }
func (h *codexDesktopHost) SteerBlocked(id string) bool { return h.n.steerBlocked(id) }
func (h *codexDesktopHost) DesktopQuestionUnavailable(id string) bool {
	return h.n.desktopQuestionUnavailable(id)
}

func (h *codexDesktopHost) NativeQuestionVisible(row proto.Session, _ any) bool {
	return h.n.nativeQuestionVisible(row, h.n.ownPersonaOf)
}

func (h *codexDesktopHost) OwnPersonaOf() any { return h.n.ownPersonaOf() }

func (h *codexDesktopHost) CodexCardsNow(ctx context.Context, session string) []codexdesktop.QuestionCard {
	cards := h.n.codexCardsNow(ctx, session)
	out := make([]codexdesktop.QuestionCard, 0, len(cards))
	for i := range cards {
		out = append(out, toCdxCard(&cards[i]))
	}
	return out
}

func (h *codexDesktopHost) CodexAppHistoryFile(src codexdesktop.Source) string {
	return h.n.codexAppHistoryFile(toNodeSource(src))
}

func (h *codexDesktopHost) RefreshCodexAppHistory(session string) error {
	return h.n.refreshCodexAppHistory(session)
}

func (h *codexDesktopHost) CodexSourceArchived(id string, src codexdesktop.Source, pass codexdesktop.ListPass) bool {
	return h.n.codexSourceArchived(id, toNodeSource(src), cdxNodePass(pass))
}

func (h *codexDesktopHost) TranscriptFile(id string) (codexdesktop.TranscriptFileHandle, error) {
	f, err := h.n.file(id)
	if err != nil {
		return nil, err
	}
	return cdxTranscriptFile{f: f}, nil
}

func (h *codexDesktopHost) RefreshTranscript(id string, fh codexdesktop.TranscriptFileHandle) error {
	if tf, ok := fh.(cdxTranscriptFile); ok && tf.f != nil {
		return h.n.refresh(id, tf.f)
	}
	return nil
}

func (h *codexDesktopHost) Echoed(id string, fh codexdesktop.TranscriptFileHandle, items []proto.Item) []proto.Item {
	if tf, ok := fh.(cdxTranscriptFile); ok && tf.f != nil {
		return h.n.echoed(id, tf.f, items)
	}
	return items
}

func (h *codexDesktopHost) SaveImages(images []proto.Image) ([]string, error) {
	return h.n.saveImages(images)
}

func (h *codexDesktopHost) Execution() *sessionexec.Directory { return h.n.execution() }

func (h *codexDesktopHost) WithSendTrace(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sendTraceKey{}, id)
}

func (h *codexDesktopHost) SendTrace(ctx context.Context) string {
	id, _ := ctx.Value(sendTraceKey{}).(string)
	return id
}

func (h *codexDesktopHost) OnceID(ctx context.Context) assistantwire.RelayOnceID {
	return runtimeextras.OnceIDFrom(ctx)
}

func (h *codexDesktopHost) CodexAppPick(id string) (codexdesktop.AppPick, bool) {
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	if p := h.n.modes[id].App; p != nil {
		return codexdesktop.NewAppPick(p.model, p.modelAt, p.effort, p.hasEffort, p.effortAt), true
	}
	return codexdesktop.AppPick{}, false
}

func (h *codexDesktopHost) ModifyCodexAppPick(id string, fn func(codexdesktop.AppPick) codexdesktop.AppPick) {
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	if h.n.modes == nil {
		h.n.modes = map[string]sessionModes{}
	}
	var cur codexdesktop.AppPick
	if p := h.n.modes[id].App; p != nil {
		cur = codexdesktop.NewAppPick(p.model, p.modelAt, p.effort, p.hasEffort, p.effortAt)
	}
	next := fn(cur)
	m := h.n.modes[id]
	m.App = &codexAppPick{
		model:     next.Model(),
		modelAt:   next.ModelAt(),
		effort:    next.Effort(),
		hasEffort: next.HasEffort(),
		effortAt:  next.EffortAt(),
	}
	h.n.modes[id] = m
}

func (h *codexDesktopHost) AppModelMeta(home, model string) (codexdesktop.CodexModelEfforts, bool) {
	e, ok := h.n.codexAppModelMeta(home, model)
	if !ok {
		return codexdesktop.CodexModelEfforts{}, false
	}
	return codexdesktop.NewCodexModelEfforts(e.levels, e.def, e.tiers), true
}

func (h *codexDesktopHost) AppThreads(home string) map[string]codexdesktop.AppThread {
	return mapCdxAppThreads(codexAppThreads(home))
}

func (h *codexDesktopHost) AppThreadOf(src codexdesktop.Source, pass codexdesktop.ListPass) (codexdesktop.AppThread, bool) {
	return mapCdxAppThread(codexAppThreadOfIn(toNodeSource(src), cdxNodePass(pass)))
}

// ---- pass adapter ----

type cdxListPass struct{ p *codexListPass }

func (a *cdxListPass) AppThreads(home string) map[string]codexdesktop.AppThread {
	if a == nil || a.p == nil {
		// A nil node pass reads the global App database/cache, exactly as
		// (*codexListPass).appThreads does.
		return mapCdxAppThreads(codexAppThreads(home))
	}
	return mapCdxAppThreads(a.p.appThreads(home))
}

func (a *cdxListPass) DirNames(home string) ([]string, error) {
	if a == nil || a.p == nil {
		return nil, nil
	}
	return a.p.dirNames(home)
}

func (a *cdxListPass) AppState(home string) *codexdesktop.AppStateView {
	if a == nil || a.p == nil {
		return nil
	}
	st := a.p.appState(home)
	if st == nil {
		return nil
	}
	return codexdesktop.NewAppStateView(st.unread, st.projectless, st.assigned, st.projects, st.order, st.sidebar)
}

func (a *cdxListPass) Stat(path string) (os.FileInfo, error) {
	if a == nil || a.p == nil {
		return os.Stat(path)
	}
	return a.p.stat(path)
}

func (a *cdxListPass) PaginatedThreadOf(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
	if a == nil || a.p == nil {
		return codexdesktop.AppThread{}, false
	}
	return mapCdxAppThread(a.p.paginatedThreadOf(toNodeSource(src)))
}

func (a *cdxListPass) HistoryLastTurns(home string) map[string]string {
	if a == nil || a.p == nil {
		return nil
	}
	return a.p.historyLastTurns(home)
}

func (a *cdxListPass) DesktopQueueCLI(home string) string {
	if a == nil || a.p == nil {
		return codexDesktopQueueCLI(home)
	}
	return a.p.desktopQueueCLI(home)
}

// wrapCdxPass wraps a node pass for the engine. A nil node pass still gets an
// adapter: its methods reproduce the nil-receiver fallbacks (global App DB /
// disk state) the node pass has.
func wrapCdxPass(p *codexListPass) *codexdesktop.CodexListPass {
	return codexdesktop.NewListPass(&cdxListPass{p: p})
}

// cdxNodePass recovers the node pass from an engine-wrapped pass. It accepts
// both the concrete wrapper and the interface form.
func cdxNodePass(p codexdesktop.ListPass) *codexListPass {
	if p == nil {
		return nil
	}
	if cp, ok := p.(*codexdesktop.CodexListPass); ok {
		p = cp.Inner()
	}
	if a, ok := p.(*cdxListPass); ok {
		return a.p
	}
	return nil
}

// ---- remote adapter ----

type cdxRemote struct{ inner *codexRemote }

func newCdxRemote(c *codexRemote) codexdesktop.Remote {
	if c == nil {
		return nil
	}
	c.cdxWrapOnce.Do(func() { c.cdxWrap = &cdxRemote{inner: c} })
	return c.cdxWrap
}

func cdxRemoteOf(r codexdesktop.Remote) *codexRemote {
	if c, ok := r.(*cdxRemote); ok {
		return c.inner
	}
	return nil
}

func (c *cdxRemote) WireCall(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.inner == nil || c.inner.wire == nil {
		return errors.New("codexdesktop: no app-server wire")
	}
	return cdxRPCError(c.inner.wire.call(ctx, method, params, out))
}

// cdxRPCError translates the node JSON-RPC error shapes into the engine's
// private classified RPC error, which the Driver matches with errors.As.
func cdxRPCError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *codexAppServerError
	if errors.As(err, &appErr) {
		return codexdesktop.NewRPCError(appErr.Code, appErr.Message)
	}
	var wireErr *codexError
	if errors.As(err, &wireErr) {
		return codexdesktop.NewRPCError(wireErr.Code, wireErr.Message)
	}
	return err
}

func (c *cdxRemote) HasWire() bool { return c != nil && c.inner != nil && c.inner.wire != nil }
func (c *cdxRemote) Context() context.Context {
	if c == nil || c.inner == nil {
		return context.Background()
	}
	return c.inner.ctx
}
func (c *cdxRemote) SpecHome() string {
	if c == nil || c.inner == nil {
		return ""
	}
	return c.inner.spec.Home
}

func (c *cdxRemote) ThreadView(id string) (codexdesktop.ThreadInfo, bool) {
	if c == nil || c.inner == nil {
		return codexdesktop.ThreadInfo{}, false
	}
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	t, ok := c.inner.threads[id]
	if !ok {
		return codexdesktop.ThreadInfo{}, false
	}
	return cdxThreadInfo(t), true
}

func (c *cdxRemote) TurnState(ctx context.Context, id string) (string, bool, bool) {
	if c == nil || c.inner == nil {
		return "", false, false
	}
	return c.inner.turnState(ctx, id)
}

func (c *cdxRemote) ApplyQueueStart(threadID, turnID string) {
	if c == nil || c.inner == nil {
		return
	}
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	if live, ok := c.inner.threads[threadID]; ok {
		live.interrupted = false
		live.externalTurn = false
		live.status = proto.StatusWorking
		if turnID != "" {
			live.turn = turnID
			live.personaTurn = turnID
		}
		live.revision++
		c.inner.threads[threadID] = live
	}
}

// ---- transcript handle ----

type cdxTranscriptFile struct{ f *transcript.File }

func (h cdxTranscriptFile) LoadedItems() ([]proto.Item, error) {
	if h.f == nil {
		return nil, nil
	}
	items, _ := h.f.LoadedItems()
	return items, nil
}

// ---- queue text cache ----

type cdxQueueCache struct{ n *Node }

func (a *cdxQueueCache) Remember(threadID string, texts []string, now time.Time) {
	a.n.codexQueues.Remember(threadID, texts, now)
}
func (a *cdxQueueCache) Append(threadID, text string, now time.Time, ttl time.Duration) {
	a.n.codexQueues.Append(threadID, text, now, ttl)
}
func (a *cdxQueueCache) Cached(threadID string, now time.Time, ttl time.Duration) ([]string, bool) {
	return a.n.codexQueues.Cached(threadID, now, ttl)
}
func (a *cdxQueueCache) Refresh(threadID string, remote codexdesktop.Remote, snap codexdesktop.QueueSnapshotFunc, after codexdesktop.QueueAfterFunc) {
	cr := cdxRemoteOf(remote)
	if cr == nil {
		return
	}
	a.n.codexQueues.Refresh(threadID, cr,
		func(c *codexRemote, tid string) ([]string, []string, error) {
			return snap(&cdxRemote{inner: c}, tid)
		},
		func(c *codexRemote, ids []string) {
			after(&cdxRemote{inner: c}, ids)
		},
	)
}

// ---- withdrawal tracker ----

type cdxWithdrawals struct{ w *codexqueue.Withdrawals }

func (a *cdxWithdrawals) NoteQueued(sessionID, home, threadID, clientID string, source int, now time.Time) {
	a.w.NoteQueued(sessionID, home, threadID, clientID, source, now)
}
func (a *cdxWithdrawals) MarkConsumed(sessionID, clientID string, now time.Time) {
	a.w.MarkConsumed(sessionID, clientID, now)
}
func (a *cdxWithdrawals) MarkWithdrawn(sessionID, clientID string, now time.Time) bool {
	return a.w.MarkWithdrawn(sessionID, clientID, now)
}
func (a *cdxWithdrawals) DropTracking(sessionID, clientID string) {
	a.w.DropTracking(sessionID, clientID)
}

func (a *cdxWithdrawals) ObserveSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool, now time.Time, within time.Duration, hasExpected func(string, string) bool) []codexdesktop.Candidate {
	raw := a.w.ObserveSnapshot(sessionID, home, threadID, clientIDs, source, authoritative, now, within, hasExpected)
	out := make([]codexdesktop.Candidate, 0, len(raw))
	for _, c := range raw {
		out = append(out, c) // codexqueue.Candidate implements codexdesktop.Candidate
	}
	return out
}

func (a *cdxWithdrawals) VerifyDeparture(cand codexdesktop.Candidate, looks []time.Duration,
	checkTranscript func(string, string) (bool, bool, bool),
	checkQueue func(codexdesktop.Candidate) (bool, bool),
	matchedLine func(string, string) bool, onWithdraw func(string, string)) {
	nc, _ := cand.(codexqueue.Candidate)
	a.w.VerifyDeparture(nc, looks, checkTranscript,
		func(c codexqueue.Candidate) (bool, bool) { return checkQueue(c) },
		matchedLine, onWithdraw)
}

func (a *cdxWithdrawals) MergeWithdrawn(sessionID string, keep map[string]time.Time, matchedLine func(string, string) bool, now time.Time) []wireids.ClientMsgID {
	return a.w.MergeWithdrawn(sessionID, keep, matchedLine, now)
}

// ---- echo log ----

type cdxEchoLog struct{ l *echoLog }

func (a *cdxEchoLog) Record(sessionID, clientID string) (codexdesktop.EchoRecord, bool) {
	r, ok := a.l.record(sessionID, clientID)
	return codexdesktop.NewEchoRecord(r.Line, r.Withdrawn), ok
}
func (a *cdxEchoLog) Forget(sessionID, clientID string) { a.l.forget(sessionID, clientID) }
func (a *cdxEchoLog) MarkQueuedWithdrawn(sessionID, clientID string, now time.Time) (codexdesktop.EchoRecord, bool, bool) {
	r, marked, matched := a.l.markQueuedWithdrawn(sessionID, clientID, now)
	return codexdesktop.NewEchoRecord(r.Line, r.Withdrawn), marked, matched
}
func (a *cdxEchoLog) HasExpected(sessionID, clientID string) bool {
	return a.l.hasExpected(sessionID, clientID)
}
func (a *cdxEchoLog) WithdrawnQueuedMap(sessionID string, now time.Time, keep time.Duration) map[string]time.Time {
	return a.l.withdrawnQueuedMap(sessionID, now, keep)
}

// ---- card store + question tail ----

type cdxCardStore struct{ n *Node }

func (a *cdxCardStore) Tail(sessionID, path string) codexdesktop.QuestionTail {
	t := a.n.cx.tail(sessionID, path)
	if t == nil {
		return nil
	}
	return &cdxQuestionTail{t: t}
}

type cdxQuestionTail struct{ t *codexTail }

func (q *cdxQuestionTail) Lock()      { q.t.mu.Lock() }
func (q *cdxQuestionTail) Unlock()    { q.t.mu.Unlock() }
func (q *cdxQuestionTail) Read() bool { return q.t.read() }
func (q *cdxQuestionTail) OpenQuestions() []codexdesktop.CodexAsk {
	asks := q.t.asks.Open()
	out := make([]codexdesktop.CodexAsk, 0, len(asks))
	for _, a := range asks {
		out = append(out, codexdesktop.NewCodexAsk(a.CallID, a.At))
	}
	return out
}
func (q *cdxQuestionTail) ExpectReply(msg string) { q.t.asks.ExpectReply(msg) }
func (q *cdxQuestionTail) ReplySeen() bool        { return q.t.asks.ReplySeen() }

// ---- registry ----

type cdxRegistry struct{ r *codexRegistry }

func (a *cdxRegistry) Lock() {
	if a.r != nil {
		a.r.mu.Lock()
	}
}
func (a *cdxRegistry) Unlock() {
	if a.r != nil {
		a.r.mu.Unlock()
	}
}

func (a *cdxRegistry) Threads() map[string]codexdesktop.Source {
	out := map[string]codexdesktop.Source{}
	if a.r == nil {
		return out
	}
	for id, s := range a.r.threads {
		out[id] = toCdxSource(s)
	}
	return out
}

func (a *cdxRegistry) LegacyHome() string {
	if a.r == nil {
		return ""
	}
	return a.r.config.LegacyHome
}

func (a *cdxRegistry) Scan() []codexdesktop.Process {
	if a.r == nil || a.r.scan == nil {
		return nil
	}
	return mapCdxProcesses(a.r.scan())
}

func (a *cdxRegistry) Checked() ([]codexdesktop.Process, bool) {
	if a.r == nil || a.r.checked == nil {
		return nil, false
	}
	ps, ok := a.r.checked()
	return mapCdxProcesses(ps), ok
}

// ---- session state ----

type cdxState struct{ s *stateFile }

func (a *cdxState) Loaded(ctx context.Context) error {
	if a.s == nil {
		return nil
	}
	return a.s.loaded(ctx)
}

func (a *cdxState) Get(id string) (codexdesktop.DesktopPending, bool) {
	if a.s == nil {
		return codexdesktop.DesktopPending{}, false
	}
	v, ok := a.s.get(id)
	if !ok {
		return codexdesktop.DesktopPending{}, false
	}
	return codexdesktop.NewDesktopPending(v.DesktopPendingModel, v.DesktopPendingEffort), true
}

func (a *cdxState) Update(id string, fn func(*codexdesktop.DesktopPending) bool) {
	if a.s == nil {
		return
	}
	a.s.update(id, func(v *sessionState) bool {
		p := codexdesktop.NewDesktopPending(v.DesktopPendingModel, v.DesktopPendingEffort)
		if !fn(&p) {
			return false
		}
		v.DesktopPendingModel = p.DesktopPendingModel()
		v.DesktopPendingEffort = p.DesktopPendingEffort()
		return true
	})
}
