package archive

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const SettingKey = "sessions.archived"
const Timeout = 3 * time.Second

type ledger struct {
	once     sync.Once
	gate     chan struct{}
	snapshot archiveread.Publication
	loaded   bool
	records  map[string]archiveread.Record
	// Pending automatic restores survive subsequent idle snapshots if a database
	// write fails. They are retried; they are never reported as persisted success.
	pending map[string]bool
	// writes counts the record writes (saveAgentArchivesLocked), which stamp each record they change.
	writes atomic.Uint64
	// tails are the machines' archive-only rows as keys (archiveread.Tail), under the gate.
	tails map[string]archiveread.Tail
}

// Mark is taken before reading a list the archive is applied to (Sessions): the records written
// after it are newer than anything the list shows.
func (svc *Owner) Mark() uint64 { return svc.ledger.writes.Load() }

// Archive mutations serialize through a cancellable gate. Readers of published
// visibility metadata do not wait for a database operation holding the gate.
func (b *ledger) lock(ctx context.Context) error {
	b.once.Do(func() { b.gate = make(chan struct{}, 1) })
	select {
	case b.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-b.gate
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *ledger) unlock() { <-b.gate }

func (svc *Owner) loadAgentArchivesLocked(ctx context.Context) error {
	b := &svc.ledger
	if b.loaded {
		return nil
	}
	store := svc.host.Store()
	if store == nil {
		return errors.New("no database")
	}
	records := map[string]archiveread.Record{}
	if _, err := store.Setting(ctx, SettingKey, &records); err != nil {
		return b.snapshot.Unread(err)
	}
	if records == nil {
		records = map[string]archiveread.Record{}
	}
	idleclose.NormalizeLoadedArchiveTitles(records)
	b.records, b.pending, b.loaded = records, map[string]bool{}, true
	b.snapshot.First(&records, svc.host.Late)
	return nil
}

func (svc *Owner) saveAgentArchivesLocked(ctx context.Context, records map[string]archiveread.Record) error {
	store := svc.host.Store()
	if store == nil {
		return errors.New("no database")
	}
	idleclose.StampArchiveWrites(svc.ledger.records, records, svc.ledger.writes.Add(1))
	if err := store.PutSetting(ctx, SettingKey, records); err != nil {
		return err
	}
	svc.ledger.records = records
	svc.ledger.snapshot.Store(&records)
	return nil
}

// Sessions includes archived and restored rows beyond the node's inventory window.
func (svc *Owner) Sessions(ctx context.Context, machine string, list []proto.Session, mark uint64) ([]proto.Session, bool, error) {
	a, changed, err := svc.applyArchives(ctx, machine, list, mark, true)
	return a.Whole(), changed, err
}

// Listed applies archive marks and activity restores to the listed rows only.
func (svc *Owner) Listed(ctx context.Context, machine string, list []proto.Session, mark uint64) ([]proto.Session, error) {
	a, _, err := svc.applyArchives(ctx, machine, list, mark, false)
	return a.List, err
}

// With rest set, applyArchives also collects the keys missing from the node's list.
func (svc *Owner) applyArchives(ctx context.Context, machine string, list []proto.Session, mark uint64, rest bool) (archiveread.Applied, bool, error) {
	if err := ctx.Err(); err != nil {
		return archiveread.Applied{List: list}, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return b.snapshot.Project(machine, list, mark, rest), false, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return archiveread.Applied{List: list}, false, err
	}
	if len(b.records) == 0 {
		return archiveread.Applied{List: list, Of: b.snapshot.Load()}, false, nil
	}
	next, listed := archiveread.PlanRestores(machine, list, b.records, b.pending, mark, time.Now)
	var saveErr error
	if next != nil {
		saveErr = svc.saveAgentArchivesLocked(ctx, next)
		if saveErr == nil {
			for key := range b.pending {
				if rec, ok := next[key]; ok && !rec.Archived {
					delete(b.pending, key)
				}
			}
		}
		listed = archiveread.MarkSessions(machine, list, b.records, b.pending, mark)
	}
	of := b.snapshot.Load()
	var t archiveread.Tail
	if rest {
		t = b.tailFor(machine, of, b.records, listed)
	}
	return archiveread.Applied{Publication: &b.snapshot, List: list, Records: b.records, Of: of, Listed: listed, Tail: t.Keys, Restored: t.Restored,
		Archived: t.Archived}, next != nil && saveErr == nil, saveErr
}

// Inventory is machine's whole list with the archive applied (Sessions), its children folded under
// their parents among the rows left listed (foldInventory).
func (svc *Owner) Inventory(ctx context.Context, machine string) ([]proto.Session, bool, error) {
	mark := svc.Mark()
	list, err := svc.host.Unarchived(machine)
	if err != nil {
		return nil, false, err
	}
	list, changed, err := svc.Sessions(ctx, machine, list, mark)
	svc.host.Fold(machine, list)
	return list, changed, err
}

// Lookup is the row machine's whole list (Inventory) has for session sid when its node does not list it:
// its archive record's, found by its key instead of by building the list with every record of the machine. Its fold
// is the caller's (foldSubset).
func (svc *Owner) Lookup(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	if err := ctx.Err(); err != nil {
		return proto.Session{}, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil { // as Sessions: the records last published
		defer b.snapshot.Read()()
		if records := b.snapshot.Load(); records != nil {
			row, ok := archiveread.RowOf(machine, sid, *records)
			return row, ok, err
		}
		return proto.Session{}, false, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return proto.Session{}, false, err
	}
	row, ok := archiveread.RowOf(machine, sid, b.records)
	return row, ok, nil
}

// tailFor is machine's Tail, kept in b.tails while records (of) and listed are the same. The gate is held.
func (b *ledger) tailFor(machine string, of *map[string]archiveread.Record, records map[string]archiveread.Record, listed string) archiveread.Tail {
	if t, ok := b.tails[machine]; ok && t.Records == of && t.Listed == listed {
		return t
	}
	t := archiveread.NewTail(machine, of, records, listed)
	if b.tails == nil {
		b.tails = map[string]archiveread.Tail{}
	}
	b.tails[machine] = t
	return t
}

func (svc *Owner) ListHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), Timeout)
	defer cancel()
	mid := r.URL.Query().Get("machine_id")
	if mid != "" {
		if m, ok := svc.host.Machine(mid); !ok {
			apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		} else {
			mid = m
		}
	}
	out := []proto.Session{}
	ext := r.Header.Get(assistantwire.RoleHeader) == "extension" // never a conversation of a space hidden from extensions (docs/extensions/extensions.md)
	for _, m := range svc.host.Machines() {
		if ctx.Err() != nil {
			return
		}
		if mid != "" && mid != m {
			continue
		}
		list, changed, err := svc.Inventory(ctx, m)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			apierr.Write(w, http.StatusInternalServerError, i18n.Err("hub-agent_archives.storage"))
			return
		}
		if changed {
			svc.host.PublishListAtArchiveMark(m)
		}
		for _, row := range fleetinventory.WithoutBlockedBots(m, list, svc.agentDirs()) {
			if ctx.Err() != nil {
				return
			}
			if row.Archived && !row.Assistant && (!row.IsHidden() || r.URL.Query().Get("include_hidden") == "1") && !(ext && svc.host.ExtensionHides(ctx, spacework.RunSpace(row))) {
				row.Manager = svc.managerID()
				row.NativeArchive = svc.native.View(m, archiveread.SessionIDOf(row))
				out = append(out, row)
			}
		}
	}
	out = fleetinventory.ReadBy(ext && svc.host.Restricted(ctx), out, func(ids []string) map[string]bool { return svc.host.TodosHidden(ctx, ids) })
	idleclose.SortArchivedSessions(out, archiveread.RuntimeListID)
	apierr.WriteJSON(w, map[string]any{"sessions": out})
}

// agentArchiveError is a refusal of an archive operation: the HTTP status and code the apps get, and its message.
type agentArchiveError struct {
	status int
	code   string
	err    error
}

func (e *agentArchiveError) Error() string { return e.err.Error() }
func (e *agentArchiveError) Unwrap() error { return e.err }

func Refuse(status int, code string, err error) error {
	return &agentArchiveError{status: status, code: code, err: err}
}

// WriteError answers an archive operation's error: its refusal, else a storage failure.
func (svc *Owner) WriteError(w http.ResponseWriter, err error) {
	var refusal *agentArchiveError
	if errors.As(err, &refusal) {
		apierr.WriteCode(w, refusal.status, refusal.code, refusal.err)
		return
	}
	svc.host.Logf("agent archive: %v", err)
	apierr.Write(w, http.StatusInternalServerError, i18n.Err("hub-agent_archives.storage"))
}

// agentArchiveTarget is machine mid's session sid as the archive sees it (the overlay applied), with the canonical
// machine id; a refusal when there is no such machine or session, or it is an assistant conversation (those archive
// in their own API). Every other agent, whatever its runtime, archives the same way.
func (svc *Owner) agentArchiveTarget(ctx context.Context, mid, sid string) (proto.Session, error) {
	m, ok := svc.host.Machine(mid)
	if !ok {
		return proto.Session{}, Refuse(http.StatusNotFound, "", i18n.Err("devices-api.unknown_machine"))
	}
	list, _, err := svc.Inventory(ctx, m)
	if err != nil {
		return proto.Session{}, err
	}
	for _, row := range list {
		if row.SessionID != sid {
			continue
		}
		if row.Assistant {
			return proto.Session{}, Refuse(http.StatusBadRequest, "", i18n.Err("hub-agent_archives.unsupported"))
		}
		row.MachineID = m
		if screencard.Ended(row) {
			row.PendingInteractions = max(0, row.PendingInteractions-svc.host.WithdrawScreenCards(row, func(ix proto.Interaction) bool {
				latest, found := svc.host.NodeSession(row.MachineID, ix.SessionID)
				return !found || screencard.Ended(latest) || svc.ledger.snapshot.Archived(row.MachineID, latest)
			}))
			if row.State == proto.StateNeedsYou && row.PendingInteractions == 0 {
				row.State, row.BackgroundWorking = fleetstate.StateWithBackground(fleetstate.AgentState(row, row.SeenAt), row)
			}
		}
		return row, nil
	}
	return proto.Session{}, Refuse(http.StatusNotFound, "", i18n.Err("hub-deleted_sessions.unknown"))
}

// Set archives (or restores) machine mid's session sid: the one way every caller changes an agent's
// archive state (the apps' routes, "Archive and close", the assistant's tools). A busy session is refused (409).
// The record is the manager's; the session's source stays as it is.
func (svc *Owner) Set(ctx context.Context, mid, sid string, archived bool) (proto.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	row, err := svc.agentArchiveTarget(ctx, mid, sid)
	if err != nil {
		return row, err
	}
	if archived && archiveread.ArchiveBusy(row) {
		return row, Refuse(http.StatusConflict, "agent_busy", i18n.ErrEnglish("hub-agent_archives."+archiveread.BusyRefusalKey(row, false)))
	}
	changedAt, err := svc.RecordAt(ctx, row, archived)
	if err != nil {
		return row, err
	}
	row.ArchiveChangedAt = archiveread.ChangedAt(changedAt)
	if archived {
		row.SetArchiveSource(idleclose.ArchiveSourceFrom(ctx))
	} else {
		row.SetArchiveSource(nil)
	}
	svc.host.PublishListAtArchiveMark(row.MachineID)
	svc.host.RefreshDirectionTree(false)
	return row, nil
}

func (svc *Owner) SetHTTP(w http.ResponseWriter, r *http.Request, mid string, archived bool) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-agent_archives.forbidden"))
		return
	}
	if archived && r.URL.Query().Get("force") == "1" {
		ctx := idleclose.WithArchiveSource(r.Context(), idleclose.RequestArchiveSource(r, proto.ArchiveSourceUser, proto.ArchiveActionForceArchive, textfmt.Clip))
		if err := svc.ForceClose(ctx, mid, r.PathValue("sid")); err != nil {
			svc.WriteError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "archived": true, "close": map[string]any{"closed": true, "outcome": CloseClosed}})
		return
	}
	if archived && r.URL.Query().Get("close") == "1" {
		svc.archiveAndCloseHTTP(w, r, mid)
		return
	}
	action := proto.ArchiveActionArchive
	if !archived {
		action = proto.ArchiveActionUnarchive
	}
	ctx := idleclose.WithArchiveSource(r.Context(), idleclose.RequestArchiveSource(r, proto.ArchiveSourceUser, action, textfmt.Clip))
	row, err := svc.Set(ctx, mid, r.PathValue("sid"), archived)
	if err != nil {
		svc.WriteError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true, "native": svc.native.Awaited(r.Context(), row.MachineID, archiveread.SessionIDOf(row))}) // agent_archive_native.go
}

func (svc *Owner) Record(ctx context.Context, s proto.Session, archived bool) error {
	_, err := svc.RecordAt(ctx, s, archived)
	return err
}

func (svc *Owner) ChangedAt(ctx context.Context, machine, sid string) (time.Time, error) {
	if snap := svc.ledger.snapshot.Load(); snap != nil {
		defer svc.ledger.snapshot.Read()()
		return (*snap)[archiveread.RuntimeListID(machine, sid)].ChangedAt, nil
	}
	if svc.host.Store() == nil {
		return time.Time{}, nil
	}
	if err := svc.ledger.lock(ctx); err != nil {
		return time.Time{}, err
	}
	defer svc.ledger.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return time.Time{}, err
	}
	return svc.ledger.records[archiveread.RuntimeListID(machine, sid)].ChangedAt, nil
}

// RecordAt also returns the generation it wrote: a close started for this archive must complete only for
// that same generation, not for a restore or re-archive written while its node call was out.
func (svc *Owner) RecordAt(ctx context.Context, s proto.Session, archived bool) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return time.Time{}, err
	}
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	if err := ctx.Err(); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	snapshot := archiveread.Snapshot(s)
	snapshot.SessionID = archiveread.SessionIDOf(s) // a pane's row: its conversation's own id
	key := archiveread.RuntimeListID(s.MachineID, snapshot.SessionID)
	prev := b.records[key]
	if exp, hasExp := idleclose.ExpectedArchiveGen(ctx); hasExp && !prev.ChangedAt.Equal(exp) {
		b.unlock()
		return time.Time{}, idleclose.ErrArchiveGenerationChanged
	}
	next := maps.Clone(b.records)
	rec, changedAt := idleclose.BuildArchiveRecord(prev, snapshot, s, archived, time.Now().UTC(), idleclose.ArchiveSourceFrom(ctx))
	next[key] = rec.Continues(s.MachineID, s, b.records)
	if err := svc.saveAgentArchivesLocked(ctx, next); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	delete(b.pending, key)
	if idleclose.ShouldQueueNativeArchive(next[key], prev, archived, svc.native.Asked(key)) {
		svc.native.WantedWithGuard(snapshot, archived, idleclose.RetirementToken(ctx), archived && idleclose.RequiresRetirementToken(s, idleclose.ArchiveSourceFrom(ctx)))
	}
	b.unlock()
	if archived {
		svc.host.WithdrawScreenCards(s, func(proto.Interaction) bool { return svc.ledger.snapshot.Archived(s.MachineID, s) })
		svc.host.EndDepartedCodexQuestions(s.MachineID)
		svc.host.MarkRead(ctx, s)
		if !s.Assistant && s.Cwd != "" && s.Status == proto.StatusOffline {
			svc.reclaimOnArchiveAsync(ctx, s.MachineID, snapshot.SessionID, s.Cwd)
		}
	}
	return changedAt, nil
}

func (svc *Owner) Routes(handle func(string, http.HandlerFunc)) {
	handle("GET /api/v1/sessions/archived", svc.ListHTTP)
	handle("POST /api/v1/sessions/{mid}/{sid}/archive", func(w http.ResponseWriter, r *http.Request) {
		svc.SetHTTP(w, r, r.PathValue("mid"), true)
	})
	handle("POST /api/v1/sessions/{mid}/{sid}/unarchive", func(w http.ResponseWriter, r *http.Request) {
		svc.SetHTTP(w, r, r.PathValue("mid"), false)
	})
}

// Refusal distinguishes a rejected request from a storage error.
func Refusal(err error) (status int, code string, ok bool) {
	var r *agentArchiveError
	if !errors.As(err, &r) {
		return 0, "", false
	}
	return r.status, r.code, true
}
