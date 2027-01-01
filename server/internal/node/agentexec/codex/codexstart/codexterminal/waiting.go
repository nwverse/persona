package codexterminal

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// StartFacts is what a Codex start in mode leaves on its record. dedicated: its task instructions have a channel
// of their own.
func StartFacts(mode string, e modelswitch.Execution, began time.Time, dedicated bool) recordwire.CodexStart {
	kept, then := codex.KeptStartMode(mode, e.PlanThen)
	return recordwire.CodexStart{Mode: kept, PlanThen: then, Began: began, Dedicated: dedicated}
}

// codexLook is what the looks for one waiting row's thread have come to (lookForCodexThreads).
type codexLook struct {
	// judged counts the looks each new thread in the directory went through without being attached: after
	// codexJudgeLooks it no longer makes every look scan the processes (one Codex outside herdr in the same repository
	// would have it scan every second for as long as the row waits).
	judged map[string]int
	// note is why the last look, or the first message, attached nothing; logged when it changes; n.Scan.mu.
	note string
	// missing counts the looks in a row that found no codex in the pane.
	missing int
}

var (
	// codexWaitTick is how often the waiting rows' threads are looked for.
	WaitTick = time.Second
	// codexBoxWait is how long a first message waits for Codex's input box (models loading, MCP servers starting).
	BoxWait = 20 * time.Second
	// codexFirstWait is how long a first message waits for its thread once typed.
	FirstWait = 45 * time.Second
	// codexWaitGone is how many looks in a row may find no codex in a waiting row's pane before the row goes.
	WaitGone = 10
	// codexStartPoll is how often a start or a first message looks at Codex's screen and threads again.
	StartPoll = 500 * time.Millisecond
)

// answerCodexStartDialog answers what Codex shows before its input box (codexstart.DialogKeys); true when it did.
func (n WaitDriver) answerCodexStartDialog(ctx context.Context, pane, text string) bool {
	keys := codexstart.DialogKeys(text)
	if keys == nil {
		return false
	}
	_ = n.IO.SendKeys(ctx, pane, keys...)
	_ = hooks.SleepContext(ctx, codexdialog.DialogPause)
	return true
}

// Start starts looking for the threads of the waiting rows, one just added; the scanner owns its running flag.
func (n WaitDriver) Start() bool {
	n.Scan.mu.Lock()
	defer n.Scan.mu.Unlock()
	if n.Scan.Active() {
		return false
	}
	n.Scan.running.Store(true)
	var disconnected <-chan struct{}
	if n.Peer != nil {
		disconnected = n.Peer.Done()
	}
	go n.run(WaitTick, disconnected)
	return true
}

// Plan returns the active waiting row for pane in view, or builds
// one to be atomically restored inside PaneBook.CommitScan without pre-commit mutation.
func (n WaitDriver) Plan(v panes.View, pane string) (w *panes.Wait, needsRestore bool) {
	w, id := v.Wait(pane), v.Session(pane)
	if w != nil || !codexask.IsWaitID(id) || n.State == nil {
		return w, false
	}
	st, ok := n.State.Get(id)
	if !ok || st.Pane() != pane {
		return nil, false
	}
	return panes.NewWait(id, pane, st.Cwd(), st.StartedAt(), st.Launcher() == "", ""), true
}

// codexHeld is what the Codex processes hold open now: by herdr pane, the threads its own codex process (not an
// app-server) writes; and every thread such a process holds, with its pane ("" outside herdr).
type held struct {
	ByPane   map[string][]heldThread
	Owner    map[string]string
	Complete bool // every process could be read
}

type Held = held

type heldThread struct{ Home, ID, Path string }

// Holders scans the Codex processes and the rollouts they hold open.
func (n WaitDriver) Holders() Held {
	held := Held{ByPane: map[string][]heldThread{}, Owner: map[string]string{}}
	var procs []codexdiscovery.Process
	listed := true
	if n.Pool != nil {
		procs, listed = n.Pool.Scan()

	}
	var tuis []codexdiscovery.Process
	for _, p := range procs {
		if p.Endpoint == "" { // an app-server holds the threads of every client it serves
			tuis = append(tuis, p)
		}
	}
	open, read := n.Files.OpenFiles(tuis)
	held.Complete = listed && read
	for _, p := range tuis {
		home := codexhome.CanonicalHome(cmp.Or(p.Home, n.DefaultHome), n.Home, n.Files.RealPath)
		var pane string
		switch {
		case p.Pane != "":
			pane = n.Files.ObservedPane(p.Pane, p.HerdrSession)
		case p.HerdrCore != "":
			pane = host.PaneRef{Kind: host.HerdrCore, ID: p.HerdrCore}.String()
		case p.TernPane != "":
			pane = host.PaneRef{Kind: host.Tern, ID: p.TernPane}.String()
		case p.OrcaPane != "":
			pane = host.PaneRef{Kind: host.Orca, ID: p.OrcaPane}.String()
		}
		for _, path := range open[p.PID] {
			if !codexdesktop.PathWithin(path, home) {
				continue
			}
			thread := codexhistory.RolloutThreadID(home, path)
			if thread == "" || codexhistory.MetaOf(home, path).Sub {
				continue
			}
			id := n.Pool.PublicID(home, thread)
			if n.Files.SessionBlocked(p.HerdrSession) && !n.Files.KeepThread(id, p.HerdrSession) {
				continue
			}
			held.Owner[id] = pane
			if pane != "" {
				held.ByPane[pane] = append(held.ByPane[pane], heldThread{Home: home, ID: id, Path: path})
			}
		}
	}
	return held
}

// newThread is a thread begun since a waiting row, with its first message.
type newThread struct {
	ID, First string
	Began     time.Time
}

// newCodexThreads are the threads begun in w's directory since w began that have their first message, no other
// pane runs and no Codex process holds open for a pane other than w's. The filter order and ownership rules are
// codexask.SelectNewLazyThreads; this method only collects the rollout metadata and supplies the read/register ports.
func (n WaitDriver) Candidates(w *panes.Wait, held Held) []newThread {
	resolved := w.Cwd()
	if r, err := filepath.EvalSymlinks(w.Cwd()); err == nil {
		resolved = r
	}
	filter := codexask.NewThreadFilter(w.Pane(), w.Cwd(), resolved, w.Began(), held.Owner,
		func(id string) (string, bool) {
			if a, live := n.Rows.Agent(id); live {
				return a.PaneID, true
			}
			return "", false
		}, localpath.SameDir)
	selected := codexask.SelectNewLazyThreads(slices.Collect(n.Files.RecentThreads(w.Pane())), filter)
	out := make([]newThread, 0, len(selected))
	for _, t := range selected {
		out = append(out, newThread{ID: t.ID(), First: t.First(), Began: t.Began()})
	}
	return out
}

// Choose is the thread rules 1 and 2 give a waiting row, and which rule; "" for none. The matching rules
// live in codexask.ChooseHeldThread.
func (n WaitDriver) Choose(w *panes.Wait, held Held) (string, string) {
	named, titled := w.Threads()
	byPane := map[string][]codexask.HeldThread{}
	for pane, ts := range held.ByPane {
		byPane[pane] = make([]codexask.HeldThread, len(ts))
		for i, t := range ts {
			byPane[pane][i] = codexask.NewHeldThread(t.Home, t.ID, t.Path)
		}
	}
	core := codexask.NewHeldThreads(byPane, held.Owner, held.Complete)
	return codexask.ChooseHeldThread(core, w.Pane(), named, titled)
}

// codexTitleThread is the thread a waiting pane's title names ("<name> | <directory>"), when exactly one thread of
// the pane's Codex home has that whole name: what a /resume in that Codex shows, which on the shared app-server no
// process of the pane's holds (rule 1) and no new thread begins (rules 3, 4). A name cut short ("…") or shared by two
// threads names none.
func (n Identity) TitleThread(home string, a host.Agent) string {
	name, _, ok := codexrewrite.TitleName(a.Title)
	if !ok || strings.HasSuffix(name, "...") || strings.HasSuffix(name, "…") {
		return ""
	}
	var found []string
	for _, id := range codexhistory.ThreadsNamed(home, func(t string) bool { return t == name }) {
		if p := codexhistory.RolloutPath(home, id); p != "" && codexhistory.MetaOf(home, p).Sub {
			continue
		}
		found = append(found, id)
	}
	if len(found) != 1 {
		return ""
	}
	return n.Pool.PublicID(home, found[0])
}

// lookForCodexThreads looks for the waiting rows' threads every `every` (codexWaitTick, read by the caller) until none
// waits or this node's connection ends. A new node restores the rows from state.load.
func (n WaitDriver) run(every time.Duration, disconnected <-chan struct{}) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for tick := 0; ; tick++ {
		select {
		case <-disconnected:
			n.Scan.mu.Lock()
			n.Scan.running.Store(false)
			n.Scan.mu.Unlock()
			return
		case <-ticker.C:
		}
		waits, _ := n.Next()
		if len(waits) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		n.Probe(ctx, waits, tick%codexWaitScanEvery == 0)
		cancel()
	}
}

// codexLookLocked is what the looks for w's thread have come to so far; the scanner owns its running flag. The look itself is the
// only one to read or write its counts, so it may let go of the lock.
func (n WaitDriver) codexLookLocked(w *panes.Wait) *codexLook {
	look := n.Scan.looks[w]
	if look == nil {
		if n.Scan.looks == nil {
			n.Scan.looks = map[*panes.Wait]*codexLook{}
		}
		look = &codexLook{judged: map[string]int{}}
		n.Scan.looks[w] = look
	}
	return look
}

// codexWaitScanEvery: with no new thread in a waiting row's directory and none named by herdr, the Codex processes
// are Scanned only every this many looks (a row may wait for hours; a scan lists every process's environment). A
// thread rule 1 finds with no new rollout is an older one the user resumed in that Codex.
const codexWaitScanEvery = 15

// lookForCodexThreadsOnce is one look: each row whose thread rule 1 or 2 knows is attached, then rule 4 over the
// rest; a row whose pane runs no codex any more goes. The processes are Scanned when a row has a thread to find or
// full says so.
func (n WaitDriver) Probe(ctx context.Context, waits []*panes.Wait, full bool) {
	var live []*panes.Wait
	for _, w := range waits {
		if n.Gone(ctx, w) {
			continue
		}
		live = append(live, w)
		n.Scan.mu.Lock()
		reported, titled := w.Threads()
		look := n.codexLookLocked(w)
		n.Scan.mu.Unlock()
		if reported != "" || titled != "" {
			full = true
		}
		for _, t := range n.Candidates(w, Held{}) {
			if codexask.JudgeBelow(look.judged, t.ID, JudgeLooks) {
				full = true
			}
		}
	}
	if !full {
		return
	}
	held := n.Holders()
	var rest []*panes.Wait
	for _, w := range live {
		if thread, how := n.Choose(w, held); thread != "" {
			n.Attach(ctx, w, thread, how)
			continue
		} else if how != "" {
			n.codexWaitNote(w, how)
			continue
		}
		rest = append(rest, w)
	}
	n.attachCodexByScreen(ctx, rest, held)
	for _, w := range rest {
		if n.Panes.View().WaitByID(w.ID()) != w {
			continue
		}
		n.Scan.mu.Lock()
		look := n.codexLookLocked(w)
		n.Scan.mu.Unlock()
		for _, t := range n.Candidates(w, held) {
			codexask.Judge(look.judged, t.ID)
		}
	}
}

// JudgeLooks: a new thread that no rule attached in this many looks is looked at again only with the periodic
// full scan (codexWaitScanEvery).
const JudgeLooks = 3

// WaitGone drops a waiting row whose pane runs no codex any more (WaitGone looks in a row): the user quit
// Codex before it had a thread, or closed the tab. Its terminal is left as it is.
func (n WaitDriver) Gone(ctx context.Context, w *panes.Wait) bool {
	n.Scan.mu.Lock()
	look := n.codexLookLocked(w)
	n.Scan.mu.Unlock()
	if _, live := n.Rows.Agent(w.ID()); live {
		look.missing = 0
		return false
	}
	if a, err := n.Rows.PaneAgent(ctx, w.Pane()); err == nil && a != nil && a.Agent == "codex" {
		look.missing = 0
		return false
	}
	if look.missing++; look.missing < WaitGone {
		return false
	}
	if n.Panes.DropWait(n.WaitGrants, w) { // else it went before, and the record under its id may be another row's now
		n.Ended(w)
	}
	return true
}

// Ended finishes what the book began by ending w (nil: no row ended), once the caller has let go of n.Scan.mu.
func (n WaitDriver) Ended(w *panes.Wait) {
	if w != nil {
		n.State.DetachPane(w.ID())
		n.IO.Logf("codex %s: left its pane before it had a thread; row %s goes", w.Pane(), w.ID())
		n.Rows.Changed()
	}
}

// attachCodexByScreen is rule 4, for the rows whose codex process holds no rollout (the TUI of a shared app-server):
// a row takes a thread only when that thread is the one new thread in its directory since it began, the thread is
// at least two seconds old (a codex process of its own would hold it by then: rule 1), and its first message shows
// on the screen of this row's pane and of no other waiting row's.
func (n WaitDriver) attachCodexByScreen(ctx context.Context, waits []*panes.Wait, held Held) {
	if len(waits) == 0 {
		return
	}
	screens := map[string]string{}
	screenOf := func(pane string) string {
		if s, ok := screens[pane]; ok {
			return s
		}
		text, _ := n.IO.ReadPane(ctx, pane, "recent", 200)
		screens[pane] = text
		return text
	}
	all := n.Panes.View().Waits()
	for _, w := range waits {
		threads := n.Candidates(w, held)
		switch {
		case len(threads) == 0:
			continue
		case len(threads) > 1:
			n.codexWaitNote(w, fmt.Sprintf("%d new threads in its directory", len(threads)))
			continue
		case time.Since(threads[0].Began) < 2*time.Second:
			continue
		}
		t := threads[0]
		var on []string
		for _, o := range all {
			if codexask.MessageShown(screenOf(o.Pane()), t.First) {
				on = append(on, o.Pane())
			}
		}
		decision := codexask.ScreenRule(codexask.NewThread(t.ID, t.First, t.Began), on, w.Pane(), time.Now())
		switch {
		case decision.Attach():
			n.Attach(ctx, w, t.ID, "its first message shows on this pane only")
		case decision.Note() != "":
			n.codexWaitNote(w, decision.Note())
		}
	}
}

// codexWaitNote logs why a waiting row has no thread yet, once per reason.
func (n WaitDriver) codexWaitNote(w *panes.Wait, note string) {
	n.Scan.mu.Lock()
	look := n.codexLookLocked(w)
	changed := look.note != note
	look.note = note
	n.Scan.mu.Unlock()
	if changed {
		n.IO.Logf("codex %s: row %s not attached: %s", w.Pane(), w.ID(), note)
	}
}

// Attach binds w's pane to the thread and forwards requests that still name the waiting row; false: no change.
func (n WaitDriver) Attach(ctx context.Context, w *panes.Wait, thread, how string) bool {
	thread = n.Binding.NormalizedThread(w.Pane(), thread)
	if thread == "" || thread == w.Excluded() || thread == w.ID() {
		return false
	}
	attached := n.Binding.PromoteWaiting(w, thread)
	if !attached {
		return false
	}
	n.IO.Logf("codex %s: thread %s attached to row %s (%s)", w.Pane(), thread, w.ID(), how)
	if !w.Manual() {
		n.Binding.NameTab(ctx, w.Pane(), thread)
		if w.Excluded() != "" {
			mark := n.Binding.TerminalOwner(thread)
			if mark == w.ID() {
				n.Binding.MarkWaitingTab(ctx, w.Pane(), thread)
			}
		}
	}
	_ = n.Rows.Refresh(ctx)
	n.Rows.Changed()
	return true
}

// SendFirst types the first message into a waiting row's Codex and answers with the session of the thread it
// began; nil (and no error) when the message went in but its thread could not be told apart (rule 3 found two), in
// which case the row stays until rule 1 or 2 knows it.
func (n WaitDriver) SendFirst(ctx context.Context, w *panes.Wait, text string, images []proto.Image) (*proto.Session, error) {
	if len(images) > 0 {
		return nil, sessionexec.Refusal("codex_first_text", "Codex 的第一条消息只能是文字：去掉图片或文件再发，这次什么都没输入。", nil)
	}
	if strings.TrimSpace(text) == "" {
		return nil, sessionexec.Refusal("codex_first_text", "第一条消息是空的，这次什么都没输入。", nil)
	}
	if err := n.codexBoxFor(ctx, w.Pane()); err != nil {
		return nil, err
	}
	text = n.Text.Inert(text) // as typed: the thread's first message is matched against it
	sent := time.Now()
	if err := n.Composer.FirstInput(ctx, w.Pane(), text); err != nil {
		return nil, err
	}
	n.Exec.Input().Typed(w.Pane(), text)
	thread, how, err := n.waitFirstThread(ctx, w, text, sent)
	if err != nil {
		return nil, err
	}
	if thread == "" {
		n.codexWaitNote(w, how)
		return nil, nil
	}
	if !n.Attach(ctx, w, thread, how) {
		thread = n.Panes.View().Attached(w.ID()) // another look attached it, or the candidate belongs to a different pane
		if thread == "" {
			return nil, nil
		}
	}
	return n.Session(w, thread), nil
}

// Session is the session of the thread w became, as listed, else as its pane runs it.
func (n WaitDriver) Session(w *panes.Wait, thread string) *proto.Session {
	a, ok := n.Rows.Agent(thread)
	if !ok {
		a = host.Agent{Agent: "codex", PaneID: w.Pane(), Cwd: w.Cwd(), AgentStatus: proto.StatusWorking}
	}
	s := n.Rows.SessionRow(thread, a)
	s.Agent = "codex"
	return s
}

// waitFirstThread waits for the thread a first message typed at sent began: rule 1 or 2, else rule 3. "" with the
// reason when rule 3 found more than one; an error when none came in FirstWait (the message went in: it may
// still make its thread, so it is not to be sent again).
func (n WaitDriver) waitFirstThread(ctx context.Context, w *panes.Wait, text string, sent time.Time) (string, string, error) {
	deadline := time.Now().Add(FirstWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", "", sessionexec.Uncertain(ctx.Err())
		case <-time.After(StartPoll):
		}
		if n.Panes.View().WaitByID(w.ID()) != w { // attached meanwhile (the look found it first)
			if t := n.Panes.View().Attached(w.ID()); t != "" {
				return t, "attached by the look", nil
			}
			return "", "", codexask.FirstUnconfirmed("Codex 在会话出现前离开了这个标签")
		}
		held := n.Holders()
		if thread, how := n.Choose(w, held); thread != "" {
			return thread, how, nil
		}
		candidates := n.Candidates(w, held)
		threads := make([]codexask.Thread, len(candidates))
		for i, t := range candidates {
			threads[i] = codexask.NewThread(t.ID, t.First, t.Began)
		}
		match := codexask.MatchFirstMessage(threads, text, sent)
		switch {
		case len(match) == 1:
			return match[0], "its first message is the one sent", nil
		case len(match) > 1:
			return "", fmt.Sprintf("%d new threads begin with the message sent", len(match)), nil
		}
	}
	return "", "", codexask.FirstUnconfirmed(fmt.Sprintf("消息已经输入 Codex，但 %d 秒内没等到它的会话出现：在电脑上看看", int(FirstWait.Seconds())))
}

// codexBoxFor brings a waiting row's Codex to its empty input box for the first message (BoxWait at most): the
// trust dialog and an update offer are answered, a model still loading and MCP servers starting are waited out, the
// transcript pager and 0.163's question pane are folded away (codexReady). A draft typed at the computer, an approval,
// a question or a dialog not ours to answer refuses with nothing typed; so does a box that does not come in time.
func (n WaitDriver) codexBoxFor(ctx context.Context, pane string) error {
	deadline := time.Now().Add(BoxWait)
	for {
		text, err := n.IO.ReadPane(ctx, pane, "visible", screen.DialogLines)
		if err == nil && !n.answerCodexStartDialog(ctx, pane, text) {
			s, err := n.Composer.Screen(ctx, pane)
			if err == nil {
				switch s.View {
				case screen.CodexComposer:
					if s.Draft != "" {
						return sessionexec.Refusal(screen.InputDraft, codexask.DraftMessage(s.Draft), map[string]string{"draft": s.Draft})
					}
					if !codexask.LoadingRE.MatchString(text) && !codexask.BusyStarting(text) {
						return nil
					}
				case screen.CodexTranscript, screen.CodexAsyncPane, screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog:
					if err := n.Composer.Ready(ctx, pane, true); err != nil {
						return err
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return sessionexec.Refusal("codex_not_ready", "电脑上的 Codex 还没到输入框（还在加载，或开着别的界面），这次什么都没输入。", nil)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(StartPoll):
		}
	}
}

// codexWaitCalls answers what a waiting row has no thread for: an empty conversation, nothing to watch, no modes.
// Its terminal calls are the pane's as usual (handled false).
func WaitCall(method, id string, userInputs bool) (any, error, bool) {
	switch method {
	case "session.items":
		history := "codex-wait:" + id
		if userInputs {
			return proto.UserInputIndex{Inputs: []proto.UserInputPosition{}, History: history}, nil, true
		}
		return struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
			History string       `json:"history"`
			ToSeq   int          `json:"to_seq"`
		}{Items: []proto.Item{}, History: history}, nil, true
	case "session.item", "session.image", "session.visualization":
		return nil, fmt.Errorf("no item"), true
	case "session.watch", "session.unwatch":
		return map[string]bool{"ok": true}, nil, true
	case "session.modes", "session.queue.edit", "session.queue.send_now", "session.fork":
		return nil, sessionexec.Refusal("codex_waiting", "Codex 还没收到第一条消息：这个操作要等它有了会话", nil), true
	}
	return nil, nil, false
}

func (n WaitDriver) Next() ([]*panes.Wait, int) {
	n.Scan.mu.Lock()
	defer n.Scan.mu.Unlock()
	v := n.Panes.View() // under the scanner lock: a row added since finds the look over, and starts another
	maps.DeleteFunc(n.Scan.looks, func(w *panes.Wait, _ *codexLook) bool { return v.Wait(w.Pane()) != w })
	waits := v.Waits()
	if len(waits) == 0 {
		n.Scan.running.Store(false)
	}
	return waits, len(n.Scan.looks)
}

func (s *Watch) Active() bool { return s.running.Load() }

type FirstMessage interface {
	Redirect(context.Context, string, string, []proto.Image) error
	Stopped(string) error
	Exit(context.Context, string) error
}

// DeliverFirst rechecks the row after acquiring the input turn. A second
// tap follows the thread the first send established, including its echo.
func (n WaitDriver) DeliverFirst(ctx context.Context, w *panes.Wait, text string, images []proto.Image, m FirstMessage) (*proto.Session, error) {
	if n.Panes.View().WaitByID(w.ID()) != w {
		thread := n.Panes.View().Attached(w.ID())
		if thread == "" {
			return nil, m.Stopped(w.ID())
		}
		if err := m.Redirect(ctx, thread, text, images); err != nil {
			return nil, err
		}
		return n.Session(w, thread), nil
	}
	if sessionexec.IsExitCommand(text) && len(images) == 0 {
		return nil, m.Exit(ctx, w.ID())
	}
	return n.SendFirst(ctx, w, text, images)
}
