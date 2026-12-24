package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The to-do sync keeps the owner's to-dos and the issues of one Linear team in step. It is off
// until the owner turns it on, polls (a webhook would need a public address), and decides by
// value: each link remembers what either side held when they last agreed, so a write it made
// itself never reads as a change, whatever happens to clocks, restarts or repeated runs.

const (
	syncJob         = "todo-sync"
	syncRunMost     = 100 * time.Second // the manager gives a scheduled run two minutes
	syncSettle      = 2 * time.Minute   // when a write not found by then certainly did not happen
	syncCreatesMost = 20                // new items a run makes on each side
	syncEventGap    = 30 * time.Second

	choicePersona = "persona" // keep Persona's values
	choiceLinear  = "linear"  // take Linear's values
	choiceUnlink  = "unlink"
	choiceRetry   = "retry"
	choiceAdd     = "add" // make a to-do of this issue
)

var (
	errSyncStopped   = errors.New("the sync settings changed")
	errSyncWorkspace = errors.New("the Linear API key belongs to another workspace")
	errSyncMissing   = errors.New("many linked issues are missing at once")
	errSyncFull      = errors.New("the to-do sync holds as many links as it can")
)

type todoSync struct {
	store   *syncStore
	client  func() *client
	teams   func(context.Context) ([]team, error)
	hub     todoHub
	changed func()
	// sent tells the hub's ledger of a write made in the owner's name outside its gate.
	sent func(ctx context.Context, l syncLink, what, text string)
	now  func() time.Time

	running sync.Mutex
	kickMu  sync.Mutex
	kicked  bool
	lastRun time.Time
}

// configure saves the owner's settings. Turning the sync off makes no request at all.
func (s *todoSync) configure(ctx context.Context, mode, teamID string, notes, checklist bool) error {
	if mode != syncOff && mode != syncManual && mode != syncAuto {
		return errors.New("unknown sync mode")
	}
	name, org := "", ""
	if mode != syncOff {
		teams, err := s.teams(ctx)
		if err != nil {
			return err
		}
		for _, t := range teams {
			if t.ID == teamID {
				name = cmpOr(t.Name, t.Key, t.ID)
			}
		}
		if name == "" {
			return errors.New("choose a Linear team")
		}
		if org, err = s.client().organization(ctx); err != nil {
			return err
		}
	}
	s.store.stop() // a run in progress sends nothing more
	return s.store.update(func(st *syncState) {
		if mode != syncOff {
			if st.Mode != syncAuto || st.TeamID != teamID || checklist && !st.Checklist {
				st.Since = s.now().UTC().Truncate(time.Second)
				st.Scan = st.Since
			}
			if st.Org != "" && st.Org != org {
				for id, l := range st.Links {
					if !l.Ended {
						l.Ended, l.Notice, l.Pending = true, noticeWorkspace, nil
						st.Links[id] = l
					}
				}
			}
			st.TeamID, st.Team, st.Org, st.Notes, st.Checklist = teamID, name, org, notes, checklist
		}
		st.Mode, st.LastErr, st.Fails, st.RetryAt = mode, "", 0, time.Time{}
	})
}

// kick runs the sync soon, once for any number of calls.
func (s *todoSync) kick(delay time.Duration) {
	s.kickMu.Lock()
	defer s.kickMu.Unlock()
	if s.kicked {
		return
	}
	s.kicked = true
	time.AfterFunc(delay, func() {
		s.kickMu.Lock()
		s.kicked = false
		s.kickMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), syncRunMost)
		defer cancel()
		_ = s.run(ctx)
	})
}

// heard is a to-do event: only a new to-do or a linked one is worth a run.
func (s *todoSync) heard(todoID, what string) {
	st, broken := s.store.snapshot()
	if broken || st.Mode == syncOff {
		return
	}
	known := what == "created" && st.Mode == syncAuto
	for _, l := range st.Links {
		known = known || l.TodoID == todoID && !l.Ended
	}
	if known {
		s.kickMu.Lock()
		wait := max(3*time.Second, syncEventGap-s.now().Sub(s.lastRun))
		s.kickMu.Unlock()
		s.kick(wait)
	}
}

// run is one pass over both sides. It returns the error that stopped it, already recorded.
func (s *todoSync) run(ctx context.Context) error {
	s.running.Lock()
	defer s.running.Unlock()
	st, broken := s.store.snapshot()
	if broken {
		return errSyncRecord
	}
	now := s.now()
	if st.Mode == syncOff || now.Before(st.RetryAt) {
		return nil
	}
	s.kickMu.Lock()
	s.lastRun = now
	s.kickMu.Unlock()
	c := &syncRun{s: s, st: st, gen: s.store.generation(), now: now}
	err := c.pass(ctx)
	if errors.Is(err, errSyncStopped) {
		return nil
	}
	if err == nil {
		err = c.soft
	}
	saved := s.store.update(func(st *syncState) {
		st.LastRun, st.LastErr = now.UTC(), ""
		if err == nil {
			st.Fails, st.RetryAt = 0, time.Time{}
			return
		}
		st.LastErr = syncErrorCode(err)
		if errors.Is(err, errRateLimited) {
			st.RetryAt = now.Add(min(5*time.Minute<<min(st.Fails, 4), time.Hour)).UTC()
			st.Fails++
		}
	})
	if s.changed != nil {
		s.changed()
	}
	return cmp.Or(err, saved)
}

func syncErrorCode(err error) string {
	switch {
	case errors.Is(err, errToken):
		return "token"
	case errors.Is(err, errRateLimited):
		return "rate"
	case errors.Is(err, errSyncWorkspace):
		return "workspace"
	case errors.Is(err, errSyncMissing):
		return "missing"
	case errors.Is(err, errSyncFull):
		return "full"
	case errors.Is(err, errSyncRecord):
		return "record"
	case errors.Is(err, errTodoLater), errors.Is(err, errTodoRefused):
		return "persona"
	}
	return "linear"
}

type syncRun struct {
	s    *todoSync
	st   syncState // as the run began; links are saved one by one as they change
	gen  int
	now  time.Time
	soft error // a problem that did not stop the run

	rows   map[string]todoRow
	issues map[string]syncIssue
	teams  []team
}

func (c *syncRun) pass(ctx context.Context) error {
	if c.s.hub == nil {
		return errTodoLater
	}
	list, _, err := c.s.hub.List(ctx)
	if err != nil {
		return err
	}
	c.rows = map[string]todoRow{}
	for _, r := range list {
		c.rows[r.ID] = r
	}
	var ids []string
	for id, l := range c.st.Links {
		if !l.Ended && !c.settledLongAgo(l) || c.st.Choices[id] != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if c.issues, err = c.linked(ctx, ids); err != nil {
		return err
	}
	// One deleted issue is the owner's doing; most of them at once is more likely a team the key
	// can no longer see, and links should not be ended over that.
	known, missing := 0, 0
	for _, id := range ids {
		if l := c.st.Links[id]; !l.Ended && l.Identifier != "" && c.st.Choices[id] != choiceUnlink {
			known++
			if _, ok := c.issues[id]; !ok {
				missing++
			}
		}
	}
	if missing >= 5 && missing*2 > known {
		return errSyncMissing
	}
	var fresh []syncIssue
	if c.st.Mode == syncAuto {
		found, org, err := c.s.client().syncNew(ctx, c.st.TeamID, c.st.Scan)
		if err := cmp.Or(err, c.sameWorkspace(org)); err != nil {
			return err
		}
		for _, it := range found {
			if _, linked := c.st.Links[it.ID]; !linked && !it.Trashed && issueSide(it).Status == statusOpen && syncTitle(it.Title) != "" {
				fresh = append(fresh, it)
			}
		}
		slices.SortFunc(fresh, func(a, b syncIssue) int {
			return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
		})
	}
	for _, id := range ids {
		if err := c.link(ctx, c.st.Links[id]); err != nil {
			return err
		}
	}
	if err := c.added(ctx, list, fresh); err != nil {
		return err
	}
	if c.st.Mode != syncAuto || slices.ContainsFunc(fresh, func(it syncIssue) bool { _, linked := c.st.Links[it.ID]; return !linked }) {
		return nil
	}
	// Everything created so far is taken in: look back only a little next time.
	return c.s.store.update(func(st *syncState) {
		if at := c.now.Add(-time.Hour).UTC().Truncate(time.Second); c.s.store.gen == c.gen && at.After(st.Scan) {
			st.Scan = at
		}
	})
}

// settledLongAgo reports a pair closed on both sides whose issue has not changed for a month.
// It is no longer asked for by ID; reopening its to-do brings it back.
func (c *syncRun) settledLongAgo(l syncLink) bool {
	at, err := time.Parse(time.RFC3339, l.Linear.Version)
	return err == nil && l.Pending == nil && l.Notice == "" && len(l.Conflicts)+len(l.Hints) == 0 &&
		l.Persona.Status != statusOpen && l.Linear.Status != statusOpen && c.now.Sub(at) > 30*24*time.Hour &&
		(c.rows[l.TodoID].ID == "" || c.rows[l.TodoID].side().Status != statusOpen)
}

func (c *syncRun) linked(ctx context.Context, ids []string) (map[string]syncIssue, error) {
	issues, org, err := c.s.client().syncByID(ctx, ids)
	return issues, cmp.Or(err, c.sameWorkspace(org))
}

// sameWorkspace checks an answer comes from the workspace the links were made in: in another
// one every linked issue would look deleted.
func (c *syncRun) sameWorkspace(org string) error {
	if org != "" && c.st.Org != "" && org != c.st.Org {
		return errSyncWorkspace
	}
	return nil
}

func issueSide(it syncIssue) syncSide {
	s := syncSide{Title: syncTitle(it.Title), Version: it.UpdatedAt}
	switch it.State.Type {
	case "triage", "backlog", "unstarted", "started":
		s.Status = statusOpen
	case "completed":
		s.Status = statusDone
	case "canceled", "duplicate":
		s.Status = statusCancelled
	}
	return s // an unknown kind of state leaves Status empty: no change is read into it
}

func (c *syncRun) end(l syncLink, notice string) error {
	l.Ended, l.Notice, l.Pending, l.Conflicts, l.Hints = true, notice, nil, nil, nil
	return c.save(l)
}

func (c *syncRun) save(l syncLink) error {
	c.st.Links[l.IssueID] = l
	return c.s.store.putLink(l)
}

// answered drops a choice of the owner's once it is carried out or no longer applies.
func (c *syncRun) answered(id string) error {
	was, ok := c.st.Choices[id]
	if !ok {
		return nil
	}
	return c.s.store.update(func(st *syncState) {
		if st.Choices[id] == was {
			delete(st.Choices, id)
		}
	})
}

// send records a write, makes it, and settles what is known of its outcome. done reports that
// it went through; the caller then saves the link with its new values. An unknown outcome keeps
// the record and stops the run: the next one reads before anything is written again.
func (c *syncRun) send(ctx context.Context, l *syncLink, p syncPending, write func() error) (done bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, errUnavailable
	}
	if c.s.store.generation() != c.gen {
		return false, errSyncStopped
	}
	p.At = c.s.now().UTC()
	l.Pending = &p
	if err := c.save(*l); err != nil {
		return false, err
	}
	err = write()
	switch {
	case err == nil:
		l.Pending = nil
		return true, nil
	case errors.Is(err, errTodoGone):
		return false, c.end(*l, noticePersonaDeleted)
	case errors.Is(err, errRateLimited), errors.Is(err, errToken):
		l.Pending = nil // refused before anything was done: tried again later
		return false, cmp.Or(c.save(*l), err)
	case notApplied(err), errors.Is(err, errTodoRefused):
		l.Pending, l.Notice = nil, noticeRefused
		return false, c.save(*l)
	}
	return false, err
}

// link brings one link up to date.
func (c *syncRun) link(ctx context.Context, l syncLink) error {
	choice := c.st.Choices[l.IssueID]
	switch {
	case choice == choiceUnlink:
		return cmp.Or(c.end(l, noticeUnlinked), c.answered(l.IssueID))
	case choice == choiceAdd && l.Ended:
		l = relinked(l)
	case choice == choiceRetry && l.Notice == noticeRefused:
		l.Notice = ""
	}
	if l.Notice == noticeRefused {
		return nil // waits for the owner
	}
	if l.TodoID == "" {
		return cmp.Or(c.makeTodo(ctx, l), c.answered(l.IssueID)) // the hub makes one to-do per issue, however often it is asked
	}

	it, ok := c.issues[l.IssueID]
	if !ok || it.Trashed {
		var err error
		it, err = c.s.client().syncIssue(ctx, l.IssueID)
		creating := l.Pending != nil && l.Pending.Field == ""
		switch {
		case errors.Is(err, errNotFound) && creating && c.now.Sub(l.Pending.At) < syncSettle:
			return nil
		case errors.Is(err, errNotFound) && (creating || l.Identifier == ""):
			return c.makeIssue(ctx, l) // looked up and not there: made under the same ID
		case errors.Is(err, errNotFound):
			return cmp.Or(c.end(l, noticeLinearDeleted), c.answered(l.IssueID))
		case err != nil:
			return err
		}
	}
	if l.Identifier == "" {
		c.adopt(&l, it) // the answer to its creation was lost, the issue is there
	}
	linear := issueSide(it)
	if linear.Status == "" {
		linear.Status = l.Linear.Status
	}

	row, ok := c.rows[l.TodoID]
	if !ok {
		quiet := l.Persona.Status != statusOpen && linear.Title == l.Linear.Title && linear.Status == l.Linear.Status
		if quiet && l.Pending == nil && choice == "" {
			return nil // long closed on both sides
		}
		var err error
		row, err = c.s.hub.Get(ctx, l.TodoID)
		switch {
		case errors.Is(err, errTodoGone):
			return cmp.Or(c.end(l, noticePersonaDeleted), c.answered(l.IssueID))
		case err != nil:
			c.soft = err
			return nil
		}
	}
	persona := row.side()
	l.Task = !row.personal()
	l.Identifier, l.URL, l.TeamID = it.Identifier, linearURL(it.URL), it.Team.ID

	if p := l.Pending; p != nil {
		cur, base, source := linear, &l.Linear, &l.Persona
		if p.Side == fromPersona {
			cur, base, source = persona, &l.Persona, &l.Linear
		}
		if cur.get(p.Field) == p.Value {
			base.set(p.Field, p.Value)
			source.set(p.Field, p.Source)
		} else if c.now.Sub(p.At) < syncSettle {
			return nil
		}
		l.Pending = nil
	}
	for _, field := range []string{fieldTitle, fieldStatus} {
		if err := c.field(ctx, &l, field, persona.get(field), linear.get(field), choice); err != nil {
			return err
		}
		if l.Ended || l.Notice == noticeRefused {
			return c.answered(l.IssueID)
		}
	}
	l.Persona.Version, l.Linear.Version = persona.Version, linear.Version
	if err := cmp.Or(c.save(l), c.answered(l.IssueID)); err != nil {
		return err
	}
	return c.note(ctx, l)
}

// field compares one field with what each side held last and carries a change across.
func (c *syncRun) field(ctx context.Context, l *syncLink, field, persona, linear, choice string) error {
	settled := func() {
		l.Persona.set(field, persona)
		l.Linear.set(field, linear)
		delete(l.Conflicts, field)
		delete(l.Hints, field)
		if field == fieldTitle && l.Notice == noticeHeld {
			l.Notice = ""
		}
	}
	mine, theirs := persona != l.Persona.get(field), linear != l.Linear.get(field)
	if persona == linear || !mine && !theirs {
		settled()
		return nil
	}
	now := syncDiffer{Persona: persona, Linear: linear}
	shown, waiting := l.Conflicts[field]
	if !waiting {
		shown, waiting = l.Hints[field]
	}
	keep := ""
	if waiting && shown == now { // the owner answered these very values
		keep = choice
	}
	conflict := mine && theirs
	switch {
	case keep == choicePersona || keep != choiceLinear && mine && !theirs:
		return c.toLinear(ctx, l, field, persona, linear, settled)
	case keep == choiceLinear && !l.Task || !conflict && !l.Task && !(field == fieldStatus && linear == statusCancelled):
		// Linear's change alone, or the owner's choice of it. A canceled issue is only shown:
		// a checklist has no such state.
		if done, err := c.toPersona(ctx, l, field, linear, persona, settled); done || err != nil || l.Ended || l.Notice == noticeRefused {
			return err
		}
	}
	into, from := &l.Hints, l.Conflicts
	if conflict {
		into, from = &l.Conflicts, l.Hints
	}
	delete(from, field)
	if *into == nil {
		*into = map[string]syncDiffer{}
	}
	(*into)[field] = now
	return nil
}

func (c *syncRun) toLinear(ctx context.Context, l *syncLink, field, value, linear string, settled func()) error {
	input := map[string]any{}
	if field == fieldTitle {
		if value == "" || !mayLeave(value) {
			l.Notice = noticeHeld
			return nil
		}
		input["title"] = value
	} else {
		id, err := c.stateFor(ctx, l.TeamID, value)
		if err != nil {
			return err
		}
		if id == "" {
			l.Notice = noticeRefused
			return c.save(*l)
		}
		input["stateId"] = id
	}
	// Read again just before writing: Linear has no conditional update, and an edit made since the
	// run began must become a conflict, not disappear.
	it, err := c.s.client().syncIssue(ctx, l.IssueID)
	if errors.Is(err, errNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if side := issueSide(it); side.Status != "" && side.get(field) != linear {
		return nil
	}
	var got syncIssue
	done, err := c.send(ctx, l, syncPending{Side: fromLinear, Field: field, Value: value, Source: value}, func() (err error) {
		got, err = c.s.client().syncUpdate(ctx, l.IssueID, input)
		return err
	})
	if !done || err != nil {
		return err
	}
	settled()
	l.Linear.set(field, issueSide(got).get(field)) // as Linear keeps it
	c.s.record(ctx, *l, field, value)
	return c.save(*l)
}

// toPersona writes to the owner's checklist only. done is false when the to-do turned out to
// have an Agent's work open: then the change is shown, not made.
func (c *syncRun) toPersona(ctx context.Context, l *syncLink, field, value, persona string, settled func()) (bool, error) {
	source := value
	var title *string
	var finished *bool
	if field == fieldTitle {
		if value == "" {
			return false, nil
		}
		title = &value
	} else {
		finished = ptr(value != statusOpen)
		if *finished {
			open, err := c.s.hub.OpenWork(ctx, l.TodoID)
			if err != nil || open {
				return false, err
			}
			value = statusDone
		}
	}
	// As in toLinear: what changed since the run began is looked at in the next one.
	row, err := c.s.hub.Get(ctx, l.TodoID)
	if errors.Is(err, errTodoGone) || err == nil && (row.side().get(field) != persona || !row.personal()) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	done, err := c.send(ctx, l, syncPending{Side: fromPersona, Field: field, Value: value, Source: source}, func() error {
		return c.s.hub.UpdatePersonal(ctx, l.TodoID, title, finished)
	})
	if !done || err != nil {
		return false, err
	}
	settled()
	l.Persona.set(field, value)
	return true, c.save(*l)
}

// stateFor is the team's first workflow state for a status; "" when it has none.
func (c *syncRun) stateFor(ctx context.Context, teamID, status string) (string, error) {
	if c.teams == nil {
		teams, err := c.s.teams(ctx)
		if err != nil {
			return "", err
		}
		c.teams = teams
	}
	kinds := []string{"unstarted", "backlog", "triage", "started"}
	switch status {
	case statusDone:
		kinds = []string{"completed"}
	case statusCancelled:
		kinds = []string{"canceled"}
	}
	moves := stateMoves(c.teams)[teamID]
	for _, kind := range kinds {
		for _, m := range moves {
			if m.Type == kind {
				return m.ID, nil
			}
		}
	}
	return "", nil
}

func (c *syncRun) adopt(l *syncLink, it syncIssue) {
	l.Identifier, l.URL, l.TeamID, l.Pending = it.Identifier, linearURL(it.URL), it.Team.ID, nil
	l.Linear = issueSide(it)
}

// makeIssue creates the issue of a link that has only its to-do, under the ID the link holds.
func (c *syncRun) makeIssue(ctx context.Context, l syncLink) error {
	row, ok := c.rows[l.TodoID]
	if !ok {
		var err error
		if row, err = c.s.hub.Get(ctx, l.TodoID); errors.Is(err, errTodoGone) {
			return c.end(l, noticePersonaDeleted)
		} else if err != nil {
			c.soft = err
			return nil
		}
	}
	title := row.side().Title
	if title == "" || !mayLeave(row.Title) || !mayLeave(title) {
		l.Notice = noticeHeld
		l.Pending = nil
		return c.save(l)
	}
	l.Notice, l.Task = "", !row.personal()
	text := "Persona: " + todoLink(row.ID)
	if c.st.Notes && !l.Task {
		if note := syncNote(row.Notes); note != "" {
			text = note + "\n\n" + text
		}
	}
	// An issue starts open; a to-do already closed is carried over as a change after this.
	l.Persona = syncSide{Title: title, Status: statusOpen, Version: row.side().Version}
	var it syncIssue
	done, err := c.send(ctx, &l, syncPending{Side: fromLinear, Value: title}, func() (err error) {
		it, err = c.s.client().syncCreate(ctx, l.IssueID, l.TeamID, title, text)
		return err
	})
	if !done || err != nil {
		return err
	}
	c.adopt(&l, it)
	c.s.record(ctx, l, "create", title+"\n\n"+text)
	if err := c.save(l); err != nil {
		return err
	}
	return c.note(ctx, l)
}

func (s *todoSync) record(ctx context.Context, l syncLink, what, text string) {
	if s.sent != nil {
		s.sent(ctx, l, what, text)
	}
}

// makeTodo creates the to-do of a link that has only its issue. Linear's title is kept as
// plain data; its description and comments are not copied.
func (c *syncRun) makeTodo(ctx context.Context, l syncLink) error {
	notes := "Linear " + l.Identifier
	if l.URL != "" {
		notes += "\n" + l.URL
	}
	id := ""
	done, err := c.send(ctx, &l, syncPending{Side: fromPersona, Value: l.Linear.Title}, func() (err error) {
		id, err = c.s.hub.CreateFromIssue(ctx, l.IssueID, l.Linear.Title, notes)
		return err
	})
	if !done || err != nil {
		return err
	}
	l.TodoID, l.Persona = id, syncSide{Title: l.Linear.Title, Status: statusOpen}
	if err := c.save(l); err != nil {
		return err
	}
	return c.note(ctx, l)
}

// note leaves the link on the other side too. Both calls change nothing when repeated, and the
// link holds without them, so a refusal is not a fault.
func (c *syncRun) note(ctx context.Context, l syncLink) error {
	if l.Noted || l.TodoID == "" || l.Identifier == "" {
		return nil
	}
	if c.s.store.generation() != c.gen {
		return errSyncStopped
	}
	var err error
	if l.From == fromPersona {
		if l.Paired { // an issue the owner made by hand does not name the to-do yet
			if err := c.s.client().syncAttach(ctx, l.IssueID, todoLink(l.TodoID)); err != nil && !notApplied(err) || errors.Is(err, errRateLimited) || errors.Is(err, errToken) {
				return err
			}
		}
		err = c.s.hub.NoteLink(ctx, l.TodoID, l.IssueID, strings.TrimSpace(l.Identifier+" "+l.URL))
	} else {
		err = c.s.client().syncAttach(ctx, l.IssueID, todoLink(l.TodoID))
	}
	switch {
	case errors.Is(err, errRateLimited), errors.Is(err, errToken):
		return err
	case err == nil, notApplied(err), errors.Is(err, errTodoRefused):
		l.Noted = true
		return c.save(l)
	}
	c.soft = err
	return nil
}

// relinked opens a link the owner had taken apart. What differs now is theirs to settle.
func relinked(l syncLink) syncLink {
	l.Ended, l.Notice = false, ""
	l.Persona, l.Linear = syncSide{}, syncSide{}
	return l
}

// added links what is new: what the owner picked, then, in automatic mode, their new to-dos
// and new issues.
func (c *syncRun) added(ctx context.Context, list []todoRow, fresh []syncIssue) error {
	byTodo := map[string]syncLink{}
	for _, l := range c.st.Links {
		if l.TodoID != "" && (!l.Ended || byTodo[l.TodoID].IssueID == "") {
			byTodo[l.TodoID] = l
		}
	}
	for _, id := range slices.Sorted(maps.Keys(c.st.Choices)) {
		if _, linked := c.st.Links[id]; linked {
			continue
		}
		if c.st.Choices[id] == choiceAdd {
			it, err := c.s.client().syncIssue(ctx, id)
			if err != nil && !errors.Is(err, errNotFound) {
				return err
			}
			if err == nil && syncTitle(it.Title) != "" {
				if err := c.fromIssue(ctx, it); err != nil {
					return err
				}
			}
		}
		if err := c.answered(id); err != nil {
			return err
		}
	}
	for _, id := range c.st.Picks {
		if l, linked := byTodo[id]; linked && !l.Ended {
			// already linked
		} else if linked && l.Notice == noticeUnlinked {
			if err := c.save(relinked(l)); err != nil {
				return err
			}
		} else if row, ok := c.rows[id]; ok {
			if err := c.fromTodo(ctx, row); err != nil {
				return err
			}
		}
		if err := c.s.store.update(func(st *syncState) {
			st.Picks = slices.DeleteFunc(st.Picks, func(p string) bool { return p == id })
		}); err != nil {
			return err
		}
		byTodo[id] = syncLink{TodoID: id, IssueID: "picked"}
	}
	if c.st.Mode != syncAuto {
		return nil
	}
	var ideas []todoRow
	titles := map[string]int{}
	for _, row := range list {
		if _, linked := byTodo[row.ID]; !linked && row.ownersIdea(c.st.Since, c.st.Checklist) && row.side().Title != "" {
			ideas = append(ideas, row)
			titles[row.side().Title]++
		}
	}
	slices.SortFunc(ideas, func(a, b todoRow) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID)) })
	issueTitles := map[string][]syncIssue{}
	for _, it := range fresh {
		if _, linked := c.st.Links[it.ID]; !linked {
			issueTitles[syncTitle(it.Title)] = append(issueTitles[syncTitle(it.Title)], it)
		}
	}
	made := 0
	for _, row := range ideas {
		// The same idea noted on both sides by hand: link the two instead of doubling them.
		if same := issueTitles[row.side().Title]; len(same) == 1 && titles[row.side().Title] == 1 {
			l := syncLink{IssueID: same[0].ID, TodoID: row.ID, From: fromPersona, Paired: true, Task: !row.personal(), Persona: row.side(), CreatedAt: c.now.UTC()}
			c.adopt(&l, same[0])
			if err := c.room(); err != nil {
				return err
			}
			if err := c.save(l); err != nil {
				return err
			}
			if err := c.note(ctx, l); err != nil {
				return err
			}
			continue
		}
		if made == syncCreatesMost {
			break
		}
		made++
		if err := c.fromTodo(ctx, row); err != nil {
			return err
		}
	}
	made = 0
	for _, it := range fresh {
		if _, linked := c.st.Links[it.ID]; linked {
			continue
		}
		if made == syncCreatesMost {
			break
		}
		made++
		if err := c.fromIssue(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

func (c *syncRun) room() error {
	if len(c.st.Links) >= syncLinksMost {
		return errSyncFull
	}
	return nil
}

func (c *syncRun) fromTodo(ctx context.Context, row todoRow) error {
	title := row.side().Title
	if title == "" || !mayLeave(row.Title) || !mayLeave(title) {
		if c.st.Held[row.ID] == title {
			return nil
		}
		return c.s.store.update(func(st *syncState) {
			if st.Held == nil || len(st.Held) >= 200 {
				st.Held = map[string]string{}
			}
			st.Held[row.ID] = title
		})
	}
	if _, held := c.st.Held[row.ID]; held {
		if err := c.s.store.update(func(st *syncState) { delete(st.Held, row.ID) }); err != nil {
			return err
		}
	}
	if err := c.room(); err != nil {
		return err
	}
	return c.makeIssue(ctx, syncLink{IssueID: newUUID(), TodoID: row.ID, From: fromPersona, TeamID: c.st.TeamID, CreatedAt: c.now.UTC()})
}

func (c *syncRun) fromIssue(ctx context.Context, it syncIssue) error {
	if err := c.room(); err != nil {
		return err
	}
	l := syncLink{IssueID: it.ID, From: fromLinear, CreatedAt: c.now.UTC()}
	c.adopt(&l, it)
	return c.makeTodo(ctx, l)
}

func todoLink(id string) string { return "persona://task/" + id }

// linearURL keeps a link only when it is Linear's own.
func linearURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !httpsLink(raw) || u.Hostname() != "linear.app" || len(raw) > 2000 {
		return ""
	}
	return raw
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
