// Package events owns the outbox of extension to-do events and their held verdicts.
//
//persona:layer application
package events

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the extensions are told of the todos (#5279, docs/extensions/extensions.md "Events"): todo.changed when a todo is created,
// deleted, or its title, whether it is done, its supervisor (#3484) or its chat thread changes (each carries its kind:
// concern for one of the owner's concerns, #3561), and todo.decision for every decision written on
// one. The hub hands them only to the extensions that subscribed and were granted todos.read (extmgr/todo_events.go);
// this side only says what happened, and nothing is sent while the hub carries no extensions (Publisher), nor
// of a todo an extension is not shown (changedFlush, sendEvents, #10941). One whose verdict cannot be told yet
// (todoUntold) is not dropped: it is judged again a while later (RetryAfter), and told once it can be.

// ChangedSettle is how long a change waits for the rest: what happens to todos within it is told once, as the
// todos are at its end.
const ChangedSettle = time.Second

// Limit bounds what waits to be handed to the hub and the todo.decision events that wait for their verdict
// (past it the oldest is dropped), and the todos whose todo.changed waits for its verdict (past it, by id, the rest is
// told nothing of what changed so far).
const Limit = 512

// RetryAfter is how long what waits for its verdict waits before it is judged again, doubled each time it still
// cannot be told, up to RetryMost.
const (
	RetryAfter = 30 * time.Second
	RetryMost  = 10 * time.Minute

	// ChangedHeldKey and NoticesHeldKey persist waiting extension events across manager restarts (#12216).
	ChangedHeldKey = "assistant.todo_changed_held"
	NoticesHeldKey = "assistant.todo_notices_held"
)

// RetryDelay is the wait before the tries-th judgement again (tries from 0).
func RetryDelay(tries int) time.Duration {
	d := RetryAfter
	for range min(tries, 8) {
		d *= 2
	}
	return min(d, RetryMost)
}

func savedMark(m todobook.TodoMark) savedTodoMark {
	return savedTodoMark{
		Title: m.Title(), Done: m.Done(), Failed: m.Failed(), Bound: m.Bound(), Thread: m.Thread(), Supervisor: m.Supervisor(), Kind: m.Kind(),
		HasResponsible: m.HasResponsible(), Responsible: m.Responsible(), HasExternalRun: m.HasExternalRun(), ExternalRun: m.ExternalRun(),
	}
}

func savedMarks(marks map[string]todobook.TodoMark) map[string]savedTodoMark {
	saved := make(map[string]savedTodoMark, len(marks))
	for id, m := range marks {
		saved[id] = savedMark(m)
	}
	return saved
}

func (m savedTodoMark) eventThread() *assistantwire.TodoEventThread {
	if !m.Bound {
		return nil
	}
	return &assistantwire.TodoEventThread{
		Channel:  m.Thread.Channel,
		ChatID:   assistantwire.TodoEventChatID(m.Thread.ChatID),
		ThreadID: assistantwire.TodoEventThreadID(m.Thread.ThreadID),
		Title:    m.Thread.Title,
	}
}

func (m savedTodoMark) eventResponsible() *assistantwire.TodoEventResponsible {
	if !m.HasResponsible {
		return nil
	}
	return &assistantwire.TodoEventResponsible{
		Kind:      assistantwire.TodoEventResponsibleKind(m.Responsible.Kind),
		Name:      m.Responsible.Name,
		MachineID: wireids.MachineID(m.Responsible.MachineID),
		SessionID: wireids.SessionID(m.Responsible.SessionID),
	}
}

func (m savedTodoMark) eventExternalRun() *assistantwire.TodoEventExternalRun {
	if !m.HasExternalRun {
		return nil
	}
	return &assistantwire.TodoEventExternalRun{
		Source: m.ExternalRun.Source, RunID: m.ExternalRun.RunID, Status: m.ExternalRun.Status,
		Summary: m.ExternalRun.Summary, URL: m.ExternalRun.URL, UpdatedAt: m.ExternalRun.UpdatedAt,
	}
}

type savedTodoMark struct {
	Title          string                        `json:"title"`
	Done           bool                          `json:"done,omitempty"`
	Failed         bool                          `json:"failed,omitempty"`
	Bound          bool                          `json:"bound,omitempty"`
	Thread         db.TodoThread                 `json:"thread,omitzero"`
	Supervisor     string                        `json:"supervisor,omitempty"`
	Kind           string                        `json:"kind,omitempty"`
	HasResponsible bool                          `json:"has_responsible,omitempty"`
	Responsible    todobook.TodoResponsible      `json:"responsible,omitzero"`
	HasExternalRun bool                          `json:"has_external_run,omitempty"`
	ExternalRun    assistantwire.TodoExternalRun `json:"external_run,omitzero"`
}

type savedChanged struct {
	ID    string         `json:"id"`
	Known bool           `json:"known,omitempty"`
	Was   *savedTodoMark `json:"was,omitempty"`
	Gone  *todobook.Todo `json:"gone,omitempty"`
}

type savedNotice struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

type notice struct {
	event  string
	params any
}

type queuedNotice struct {
	notice
	held bool // true while backed by NoticesHeldKey; cleared once resolved
}

// Outbox is what the todos have waiting to be told to the hub. marks is the todos as the extensions were last told
// of them (nil until the todos are loaded: nothing is told of the todos as they were found).
type Outbox struct {
	book        *todobook.Book
	bookMu      sync.RWMutex
	store       Settings
	storeMu     sync.RWMutex // store: BindStore may replace it while the worker and the timers read it (storeNow)
	host        Host
	publisherFn func() Publisher
	after       func(time.Duration, func())
	mu          sync.Mutex // marks, armed, gone, retryArmed, retries, changedSaved, changedRetryPending
	marks       map[string]savedTodoMark
	armed       bool                     // a flush is scheduled
	gone        map[string]todobook.Todo // the todos deleted since the last flush read the todos, as they last were (Gone)
	flushing    sync.Mutex

	// retryArmed: a flush is scheduled for the todos left untold (retried), retries the ones in a row so far
	// (RetryDelay); a change in between is still told after ChangedSettle.
	retryArmed          bool
	retries             int
	changedSaved        bool                    // ChangedHeldKey holds waiting entries to clear once resolved
	changedRetryPending bool                    // held todo.changed entries were restored and need arming once o.book.mu unlocks
	heldChanged         map[string]savedChanged // currently held todo.changed entries by todo ID
	changedSaveMu       sync.Mutex              // serializes PutSetting writes to ChangedHeldKey

	qmu     sync.Mutex // pending, running, idle, dropped, held, heldArmed, heldTries, heldLoaded
	pending []queuedNotice
	running bool
	idle    chan struct{} // non-nil exactly while running: closed when the worker finds the queue empty (Drain)
	dropped bool          // the log has said events are dropped, and the queue has not been empty since
	// held are the todo.decision / leader.report events whose verdict could not be told, in order, judged again once
	// heldArmed's wait is over (hold); heldTries how many times in a row they were (RetryDelay).
	held       []notice
	heldArmed  bool
	heldTries  int
	heldLoaded bool
	heldSaveMu sync.Mutex // serializes PutSetting writes to NoticesHeldKey
}

// Later schedules a timer. A zero Service or test outbox without an After collaborator still gets a real timer rather
// than a panic.
func (o *Outbox) Later(d time.Duration, f func()) {
	if o == nil || o.after == nil {
		time.AfterFunc(d, f)
		return
	}
	o.after(d, f)
}

// BindBook keeps a test-installed replacement book authoritative after Service assembly.
func (o *Outbox) BindBook(book *todobook.Book) {
	if o == nil {
		return
	}
	o.bookMu.Lock()
	o.book = book
	o.bookMu.Unlock()
}

// BindStore synchronizes a store installed or replaced after construction. A nil store preserves the no-database
// early-return semantics and must not mark recovery state loaded.
func (o *Outbox) BindStore(store Settings) {
	if o == nil {
		return
	}
	o.storeMu.Lock()
	o.store = store
	o.storeMu.Unlock()
}

// storeNow is the store bound now. An operation reads it once, so one that started before BindStore finishes on the
// store it started with.
func (o *Outbox) storeNow() Settings {
	o.storeMu.RLock()
	defer o.storeMu.RUnlock()
	return o.store
}

// startWorkerLocked starts the queue worker unless one runs. The caller holds qmu, under which it also queued what the
// worker is to send: Drain never sees queued events without the worker that sends them.
func (o *Outbox) startWorkerLocked() {
	if o.running {
		return
	}
	o.running = true
	o.idle = make(chan struct{})
	go o.sendEvents()
}

func (o *Outbox) bookNow() *todobook.Book {
	if o == nil {
		return nil
	}
	o.bookMu.RLock()
	defer o.bookMu.RUnlock()
	return o.book
}

func (o *Outbox) publisher() Publisher {
	if o == nil || o.publisherFn == nil {
		return nil
	}
	return o.publisherFn()
}

func (o *Outbox) enabled() bool {
	return o != nil && o.host != nil && o.publisher() != nil
}

func (o *Outbox) runCtx() context.Context {
	if o == nil || o.host == nil {
		return context.Background()
	}
	if ctx := o.host.RunCtx(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func (o *Outbox) publish(event string, params any) error {
	pub := o.publisher()
	if pub == nil {
		return nil
	}
	return pub.TodoEvent(event, params)
}

func (o *Outbox) logf(format string, args ...any) {
	if o == nil || o.host == nil {
		return
	}
	o.host.Logf(format, args...)
}

// Drain waits until no event is queued and the worker has finished its synchronous hold/persistence work, or ctx ends.
func (o *Outbox) Drain(ctx context.Context) error {
	if o == nil {
		return nil
	}
	for {
		o.qmu.Lock()
		if !o.running && len(o.pending) == 0 {
			o.qmu.Unlock()
			return nil
		}
		idle := o.idle
		o.qmu.Unlock()
		select {
		case <-idle: // a worker may have started since: look again
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// MarksBaseline takes the todos as they were loaded for what the extensions are told of them; the loader holds the
// todos' lock. Any todo.changed entries held across a manager restart are overlaid here so no flush runs before they
// are in place; ArmRecoveredChanged schedules their retry once the todos' lock is released.
func (o *Outbox) MarksBaseline(todos map[string]todobook.TodoMark) {
	if !o.enabled() {
		return
	}
	marks := savedMarks(todos)
	var (
		gone         map[string]todobook.Todo
		heldChanged  map[string]savedChanged
		changedSaved bool
		retryPending bool
	)
	if saved := o.loadHeldChanged(o.runCtx()); len(saved) > 0 {
		changedSaved = true
		for _, h := range saved {
			if h.ID == "" {
				continue
			}
			retryPending = true
			if h.Known && h.Was != nil {
				marks[h.ID] = *h.Was
			} else {
				delete(marks, h.ID)
			}
			if _, stillThere := todos[h.ID]; stillThere {
				h.Gone = nil
			} else if h.Gone != nil {
				if gone == nil {
					gone = map[string]todobook.Todo{}
				}
				gone[h.ID] = *h.Gone
			}
			if heldChanged == nil {
				heldChanged = map[string]savedChanged{}
			}
			heldChanged[h.ID] = h
		}
	}
	e := o
	e.mu.Lock()
	e.marks = marks
	if len(gone) > 0 {
		if e.gone == nil {
			e.gone = gone
		} else {
			for id, t := range gone {
				if _, exists := e.gone[id]; !exists {
					e.gone[id] = t
				}
			}
		}
	}
	if len(heldChanged) > 0 {
		e.heldChanged = heldChanged
	}
	if changedSaved {
		e.changedSaved = true
	}
	if retryPending {
		e.changedRetryPending = true
	}
	e.mu.Unlock()
}

func (o *Outbox) ArmRecoveredChanged() {
	if !o.enabled() {
		return
	}
	e := o
	e.mu.Lock()
	arm := e.changedRetryPending
	e.changedRetryPending = false
	e.mu.Unlock()
	if arm {
		o.retried(true)
	}
}

func (o *Outbox) loadHeldChanged(ctx context.Context) []savedChanged {
	st := o.storeNow()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, noticeTimeout)
	defer cancel()
	var saved []savedChanged
	ok, err := st.Setting(ctx, ChangedHeldKey, &saved)
	if err != nil {
		o.logf("todos: load held todo.changed: %v", err)
		return nil
	}
	if !ok || len(saved) == 0 {
		return nil
	}
	if len(saved) > Limit {
		saved = saved[len(saved)-Limit:]
	}
	return saved
}

func sortedHeldTodoChangedLocked(held map[string]savedChanged) []savedChanged {
	if len(held) == 0 {
		return []savedChanged{}
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]savedChanged, 0, len(ids))
	for _, id := range ids {
		out = append(out, held[id])
	}
	return out
}

// saveHeldChanged writes the currently held todo.changed entries; a clean flush with no prior saved entries skips
// storage altogether.
func (o *Outbox) saveHeldChanged(held []savedChanged) {
	st := o.storeNow()
	if st == nil {
		return
	}
	e := o
	e.changedSaveMu.Lock()
	defer e.changedSaveMu.Unlock()
	e.mu.Lock()
	if len(held) == 0 {
		e.heldChanged = nil
	} else {
		next := make(map[string]savedChanged, len(held))
		for _, item := range held {
			if item.Gone == nil {
				if t, ok := e.gone[item.ID]; ok {
					cp := t
					item.Gone = &cp
				}
			}
			next[item.ID] = item
		}
		e.heldChanged = next
	}
	needWrite := len(e.heldChanged) > 0 || e.changedSaved
	snap := sortedHeldTodoChangedLocked(e.heldChanged)
	e.mu.Unlock()
	if !needWrite {
		return
	}
	ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, ChangedHeldKey, snap); err != nil {
		o.logf("todos: save held todo.changed: %v", err)
		return
	}
	e.mu.Lock()
	e.changedSaved = len(snap) > 0
	e.mu.Unlock()
}

// GonePersist attaches a deleted todo's snapshot to any already-held todo.changed entry immediately so a restart
// before the next flush still has evidence to judge the deletion.
func (o *Outbox) GonePersist(gone *todobook.Todo) {
	if !o.enabled() || gone == nil {
		return
	}
	st := o.storeNow()
	if st == nil {
		return
	}
	e := o
	e.changedSaveMu.Lock()
	defer e.changedSaveMu.Unlock()
	e.mu.Lock()
	item, ok := e.heldChanged[gone.ID]
	if !ok || item.Gone != nil {
		e.mu.Unlock()
		return
	}
	cp := *gone
	item.Gone = &cp
	e.heldChanged[gone.ID] = item
	snap := sortedHeldTodoChangedLocked(e.heldChanged)
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, ChangedHeldKey, snap); err != nil {
		o.logf("todos: save held todo.changed: %v", err)
		return
	}
	e.mu.Lock()
	e.changedSaved = len(snap) > 0
	e.mu.Unlock()
}

// Gone keeps todo t, which is being deleted, for the todo.changed that tells of it: changedFlush judges it as
// it last was. The caller holds the todos' lock.
func (o *Outbox) Gone(t *todobook.Todo) {
	if !o.enabled() {
		return
	}
	e := o
	e.mu.Lock()
	if e.marks != nil {
		if e.gone == nil {
			e.gone = map[string]todobook.Todo{}
		}
		e.gone[t.ID] = todobook.CopyTodo(t)
	}
	e.mu.Unlock()
}

// ChangedSoon is called whenever the todos changed ({"type":"todos"}): it schedules telling the extensions what
// differs from what they were told, once the changes of the next ChangedSettle are in. Reading the differences from
// the todos themselves means no writer of a todo has to remember it.
func (o *Outbox) ChangedSoon() {
	if !o.enabled() {
		return
	}
	e := o
	e.mu.Lock()
	if e.armed || e.marks == nil {
		e.mu.Unlock()
		return
	}
	e.armed = true
	e.mu.Unlock()
	e.Later(ChangedSettle, o.ChangedFlush)
}

// ChangedFlush is the settle timer entry point.
func (o *Outbox) ChangedFlush() {
	if o == nil || o.host == nil {
		return
	}
	e := o
	e.mu.Lock()
	e.armed = false // before the todos are read: a change from here on schedules the next flush
	e.mu.Unlock()
	if !o.enabled() {
		return
	}
	o.flush()
}

// flush tells the extensions what differs from what they were told (changedFlush, and retried's retry).
func (o *Outbox) flush() {
	if !o.enabled() {
		return
	}
	e := o
	e.flushing.Lock()
	defer e.flushing.Unlock()
	book := o.bookNow()
	if book == nil {
		return
	}
	cur := savedMarks(book.TodoMarks())
	e.mu.Lock()
	prev := e.marks
	e.marks = cur
	gone := map[string]todobook.Todo{}
	for id, t := range e.gone {
		if _, there := cur[id]; !there { // deleted before the todos were read: told now (or never known)
			gone[id] = t
			delete(e.gone, id)
		}
	}
	e.mu.Unlock()
	if prev == nil {
		return
	}
	ids := make([]string, 0, len(cur)+len(prev))
	for id := range cur {
		ids = append(ids, id)
	}
	for id := range prev {
		if _, ok := cur[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	// What is told is judged once, a deleted todo as it last was: nothing of a todo an extension is not shown. One whose
	// verdict cannot be told yet keeps what it was last told as its mark (a deleted one is kept to be judged as it last
	// was), so the next flush, which a retry brings, tells what changed since.
	var tell []string
	for _, id := range ids {
		if now, there := cur[id]; !there || now != prev[id] {
			tell = append(tell, id)
		}
	}
	if len(tell) == 0 {
		o.saveHeldChanged(nil)
		o.retried(false)
		return
	}
	ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
	hidden, untoldVerdicts := o.host.Visibility(ctx, tell, gone)
	cancel()
	untold, dropped, shown := 0, 0, []string(nil) // shown: of the deleted
	var heldChanged []savedChanged
	for _, id := range ids {
		now, there := cur[id]
		was, known := prev[id]
		switch verdictFor(hidden, untoldVerdicts, id) {
		case verdictHidden:
			continue
		case verdictUntold:
			if untold++; untold > Limit {
				dropped++ // its mark is what it is now: nothing waits of it
				continue
			}
			item := savedChanged{ID: id, Known: known}
			e.mu.Lock()
			if known {
				e.marks[id] = was
				m := was
				item.Was = &m
			} else {
				delete(e.marks, id)
			}
			if t, ok := gone[id]; ok && !there {
				e.gone = holdGone(e.gone, gone, id, func(t *todobook.Todo) *string { return &t.PartOf })
				t = e.gone[id]
				item.Gone = &t
			} else if t, ok := e.gone[id]; ok {
				cp := t
				item.Gone = &cp
			}
			e.mu.Unlock()
			heldChanged = append(heldChanged, item)
			continue
		}
		switch {
		case there && !known:
			o.queue(notice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: now.Title, Thread: now.eventThread(), Done: now.Done, Supervisor: now.Supervisor, Kind: assistantwire.TodoChangedEventKind(now.Kind),
				Responsible: now.eventResponsible(), ExternalRun: now.eventExternalRun(), What: assistantwire.TodoCreated}})
		case there && now != was:
			o.queue(notice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: now.Title, Thread: now.eventThread(), Done: now.Done, Supervisor: now.Supervisor, Kind: assistantwire.TodoChangedEventKind(now.Kind),
				Responsible: now.eventResponsible(), ExternalRun: now.eventExternalRun(), What: assistantwire.TodoUpdated}})
		case !there:
			o.queue(notice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: was.Title, Thread: was.eventThread(), Done: was.Done, Supervisor: was.Supervisor, Kind: assistantwire.TodoChangedEventKind(was.Kind),
				Responsible: was.eventResponsible(), ExternalRun: was.eventExternalRun(), What: assistantwire.TodoDeleted}})
			shown = append(shown, id)
		}
	}
	e.mu.Lock()
	for id := range gone { // one that was never told waits too, with a deleted one that waits for it
		if _, told := prev[id]; !told && len(e.gone) > 0 && verdictFor(hidden, untoldVerdicts, id) == verdictUntold {
			e.gone = holdGone(e.gone, gone, id, func(t *todobook.Todo) *string { return &t.PartOf })
		}
	}
	e.mu.Unlock()
	ctx, cancel = context.WithTimeout(o.runCtx(), noticeTimeout)
	defer cancel()
	if err := book.TellDeleted(ctx, o.host.Store(), shown); err != nil {
		o.logf("todos: what names %d deleted todos stays untold: %v", len(shown), err)
	}
	if dropped > 0 {
		o.logf("todos: %d todos wait for their verdict: what changed of %d more is dropped", Limit, dropped)
	}
	o.saveHeldChanged(heldChanged)
	o.retried(untold > 0)
}

// retried says whether a flush left a todo untold: if so, another flush judges it again after RetryDelay
// (a change's flush in between judges it too); if not, the next wait starts from RetryAfter again.
func (o *Outbox) retried(untold bool) {
	e := o
	e.mu.Lock()
	if !untold {
		e.retries = 0
		e.mu.Unlock()
		return
	}
	if e.retryArmed {
		e.mu.Unlock()
		return
	}
	delay := RetryDelay(e.retries)
	e.retries++
	e.retryArmed = true
	e.mu.Unlock()
	e.Later(delay, func() {
		e.mu.Lock()
		e.retryArmed = false
		e.mu.Unlock()
		if o.runCtx().Err() == nil { // a manager that stopped judges nothing again
			o.flush()
		}
	})
}

// Decision tells the extensions of a decision just written (every source: one that came from the todo's own
// thread carries source "thread", for an extension that would otherwise post it back to where it was said).
func (o *Outbox) Decision(row db.TodoDecisionRow) {
	if !o.enabled() {
		return
	}
	book := o.bookNow()
	if book == nil {
		return
	}
	t, ok := book.RowSnapshot(row.TodoID)
	if !ok {
		return
	}
	m := savedMark(todobook.MarkOf(&t))
	o.queue(notice{event: assistantwire.EventTodoDecision, params: assistantwire.TodoDecisionEvent{
		ID: wireids.TodoID(row.TodoID), Title: m.Title, Thread: m.eventThread(),
		Decision: assistantwire.TodoEventDecision{
			ID: assistantwire.TodoEventDecisionID(row.ID), Question: row.Question, Choice: row.Choice, Reason: row.Reason,
			Source: row.Source, SupersedesID: assistantwire.TodoEventDecisionID(row.SupersedesID),
		}}})
}

// Queue keeps the todos' writes independent of a slow or disconnected bus: one worker hands the hub what waits, in
// order. A todo.changed for a todo that has one waiting is merged into it (assistantwire.MergeTodoChanged), so a backlog
// is at most one a todo; past Limit the oldest is dropped, and the log says so (once, until the queue is empty
// again). Like the other extension events these are best effort.
func (o *Outbox) Queue(event string, params any) {
	if !o.enabled() {
		return
	}
	o.queue(notice{event: event, params: params})
}

func (o *Outbox) queue(n notice) {
	e := o
	e.qmu.Lock()
	defer e.qmu.Unlock()
	if c, ok := n.params.(assistantwire.TodoChangedEvent); ok {
		for i, old := range e.pending {
			oldChange, isChange := old.params.(assistantwire.TodoChangedEvent)
			if !isChange || oldChange.ID != c.ID {
				continue
			}
			if merged, keep := assistantwire.MergeTodoChanged(oldChange, c); keep {
				e.pending[i].params = merged
			} else {
				e.pending = slices.Delete(e.pending, i, i+1)
			}
			return
		}
	}
	if len(e.pending) >= Limit {
		e.pending = e.pending[1:]
		if !e.dropped {
			e.dropped = true
			o.logf("todos: the extensions are behind: the oldest of %d waiting todo events is dropped", Limit)
		}
	}
	e.pending = append(e.pending, queuedNotice{notice: n})
	o.startWorkerLocked()
}

func (o *Outbox) sendEvents() {
	e := o
	for {
		e.qmu.Lock()
		if len(e.pending) == 0 {
			e.running = false
			if e.idle != nil {
				close(e.idle)
				e.idle = nil
			}
			e.dropped = false
			e.qmu.Unlock()
			return
		}
		q := e.pending[0]
		e.pending = e.pending[1:]
		e.qmu.Unlock()
		n := q.notice
		switch o.decisionVerdict(n) {
		case verdictHidden:
			if q.held {
				o.saveHeldNotices()
			}
			continue
		case verdictUntold:
			o.hold(n)
			continue
		}
		switch n.params.(type) {
		case assistantwire.TodoDecisionEvent, assistantwire.LeaderReportEvent:
			e.qmu.Lock()
			if len(e.held) == 0 {
				e.heldTries = 0 // told: the next one held waits from RetryAfter again
			}
			e.qmu.Unlock()
			n.params = o.host.Redact(n.params)
		}
		if o.publish(n.event, n.params) != nil {
			o.logf("todos: %s could not be told to the extensions", n.event)
		}
		if q.held {
			o.saveHeldNotices()
		}
	}
}

// hold keeps todo.decision / leader.report n, whose verdict could not be told, to be judged again after
// RetryDelay: back at the head of the queue, in the order they were held. Past Limit the oldest held is
// dropped.
func (o *Outbox) hold(n notice) {
	ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
	o.loadHeldNotices(ctx)
	cancel()
	e := o
	e.qmu.Lock()
	if len(e.held) >= Limit {
		e.held = e.held[1:]
		o.logf("todos: %d todo events wait for their verdict: the oldest is dropped", Limit)
	}
	e.held = append(e.held, n)
	arm := !e.heldArmed
	e.heldArmed = true
	delay := RetryDelay(e.heldTries)
	e.qmu.Unlock()
	o.saveHeldNotices()
	if arm {
		e.Later(delay, o.releaseHeld)
	}
}

// releaseHeld puts the held todo.decision / leader.report events back at the head of the queue, to be judged again.
func (o *Outbox) releaseHeld() {
	e := o
	e.qmu.Lock()
	e.heldArmed = false
	if len(e.held) == 0 || o.runCtx().Err() != nil {
		e.qmu.Unlock()
		return
	}
	released := make([]queuedNotice, len(e.held))
	for i, n := range e.held {
		released[i] = queuedNotice{notice: n, held: true}
	}
	e.pending = append(released, e.pending...)
	e.held = nil
	e.heldTries++
	o.startWorkerLocked()
	e.qmu.Unlock()
}

func marshalNotice(n notice) (savedNotice, bool) {
	switch n.event {
	case assistantwire.EventTodoDecision, assistantwire.EventLeaderReport:
	default:
		return savedNotice{}, false
	}
	raw, err := json.Marshal(n.params)
	if err != nil {
		return savedNotice{}, false
	}
	return savedNotice{Event: n.event, Params: raw}, true
}

func unmarshalNotice(sn savedNotice) (notice, bool) {
	switch sn.Event {
	case assistantwire.EventTodoDecision:
		var p assistantwire.TodoDecisionEvent
		if err := json.Unmarshal(sn.Params, &p); err != nil || p.ID == "" {
			return notice{}, false
		}
		return notice{event: sn.Event, params: p}, true
	case assistantwire.EventLeaderReport:
		var p assistantwire.LeaderReportEvent
		if err := json.Unmarshal(sn.Params, &p); err != nil {
			return notice{}, false
		}
		return notice{event: sn.Event, params: p}, true
	default:
		return notice{}, false
	}
}

func (o *Outbox) saveHeldNotices() {
	st := o.storeNow()
	if st == nil {
		return
	}
	e := o
	e.heldSaveMu.Lock()
	defer e.heldSaveMu.Unlock()
	e.qmu.Lock()
	snap := make([]savedNotice, 0, len(e.held))
	for _, n := range e.held {
		if sn, ok := marshalNotice(n); ok {
			snap = append(snap, sn)
		}
	}
	for _, q := range e.pending {
		if q.held {
			if sn, ok := marshalNotice(q.notice); ok {
				snap = append(snap, sn)
			}
		}
	}
	e.qmu.Unlock()
	if len(snap) > Limit {
		snap = snap[len(snap)-Limit:]
	}
	ctx, cancel := context.WithTimeout(o.runCtx(), noticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, NoticesHeldKey, snap); err != nil {
		o.logf("todos: save held todo notices: %v", err)
	}
}

func (o *Outbox) loadHeldNotices(ctx context.Context) bool {
	st := o.storeNow()
	if st == nil || !o.enabled() {
		return false
	}
	e := o
	e.qmu.Lock()
	if e.heldLoaded {
		e.qmu.Unlock()
		return false
	}
	e.qmu.Unlock()

	e.heldSaveMu.Lock()
	defer e.heldSaveMu.Unlock()
	e.qmu.Lock()
	if e.heldLoaded {
		e.qmu.Unlock()
		return false
	}
	e.qmu.Unlock()

	var saved []savedNotice
	ok, err := st.Setting(ctx, NoticesHeldKey, &saved)
	if err != nil {
		o.logf("todos: load held todo notices: %v", err)
		return false
	}
	var restored []notice
	if ok && len(saved) > 0 {
		restored = make([]notice, 0, len(saved))
		for _, sn := range saved {
			if n, valid := unmarshalNotice(sn); valid {
				restored = append(restored, n)
			}
		}
	}
	e.qmu.Lock()
	e.heldLoaded = true
	if len(restored) > 0 {
		combined := append(restored, e.held...)
		if len(combined) > Limit {
			combined = combined[len(combined)-Limit:]
		}
		e.held = combined
	}
	hasHeld := len(e.held) > 0
	e.qmu.Unlock()
	return hasHeld
}

// HasChangedHeld reports whether a held todo.changed entry was saved. Recovery reads it before loading the book so
// the inventory callback overlays the held baseline under the book lock.
func (o *Outbox) HasChangedHeld(ctx context.Context) bool {
	if o == nil || o.host == nil {
		return false
	}
	return len(o.loadHeldChanged(ctx)) > 0
}

func (o *Outbox) RecoverNotices(ctx context.Context) {
	if o == nil || o.host == nil || !o.loadHeldNotices(ctx) {
		return
	}
	e := o
	e.qmu.Lock()
	arm := len(e.held) > 0 && !e.heldArmed
	if arm {
		e.heldArmed = true
	}
	delay := RetryDelay(e.heldTries)
	e.qmu.Unlock()
	if arm {
		e.Later(delay, o.releaseHeld)
	}
}
