package idle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	idleArchiveAuditKey        = "sessions.idle_archive_audit"
	idleArchiveAuditPendingKey = "sessions.idle_archive_audit_pending"
	idleArchiveAuditDefaultLim = 50
	idleArchiveAuditMaxLim     = 200
	idleArchiveMaxBodyBytes    = 8 << 10

	idleArchiveAuditActionSuccess = "session_idle_archive"
	idleArchiveAuditActionRefused = "session_idle_archive_refused"
	idleArchiveAuditCorePlugin    = "core.idle_archive"

	idleArchiveAuditRetryBase = 2 * time.Second
	idleArchiveAuditRetryMax  = 30 * time.Second
)

// Refusal codes returned with HTTP 409 (or 503/502 for close/audit failures) when a guarded idle archive-and-close request is blocked.
const (
	idleArchiveCodeMainConversation         = "protected_main_conversation"
	idleArchiveCodeDirectionLead            = "protected_direction_lead"
	idleArchiveCodeAssistantConversation    = "protected_assistant_conversation"
	idleArchiveCodeUnresolvedInteraction    = "unresolved_interaction"
	idleArchiveCodeSessionBusy              = "session_busy"
	idleArchiveCodeSessionUnverified        = "session_unverified"
	idleArchiveCodeOpenTodo                 = "open_todo_session"
	idleArchiveCodeExternalSession          = "external_session"
	idleArchiveCodeSubagentSession          = "subagent_session"
	idleArchiveCodeIdleUnverified           = "idle_unverified"
	idleArchiveCodeNotIdleLongEnough        = "not_idle_long_enough"
	idleArchiveCodeCloseRefused             = "close_refused"
	idleArchiveCodeCloseFailed              = "close_failed"
	idleArchiveCodeAuditFinalizationPending = "audit_finalization_pending"
)

// Audit outcome values persisted in sessions.idle_archive_audit and plugin_audit.
const (
	idleArchiveOutcomeCloseAttempted    = "close_attempted"
	idleArchiveOutcomeArchivedAndClosed = "archived_and_closed"
	idleArchiveOutcomeRefused           = "refused"
)

type extensionAuditWriter interface {
	AddExtensionAudit(ctx context.Context, id, action, actor string, detail json.RawMessage) error
}

type idleArchivePluginAuditDetail struct {
	AuditID             assistantwire.IdleArchiveAuditID `json:"audit_id"`
	MachineID           wireids.MachineID                `json:"machine_id"`
	SessionID           wireids.SessionID                `json:"session_id"`
	IdleMinutes         int                              `json:"idle_minutes"`
	CloseTerminal       bool                             `json:"close_terminal"`
	Outcome             string                           `json:"outcome"`
	ObservedIdleSeconds *int64                           `json:"observed_idle_seconds,omitempty"`
	RefusalCode         string                           `json:"refusal_code,omitempty"`
	CloseOutcome        string                           `json:"close_outcome,omitempty"`
	Reason              string                           `json:"reason,omitempty"`
}

// Audit queue, history, retry worker and per-session serialization.
type auditBook struct {
	mu           sync.Mutex
	loaded       bool
	recovered    bool
	entries      []assistantwire.IdleArchiveAuditEntry
	pendingDirty bool
	inFlight     map[[2]string]chan struct{}
	retryRunning bool
	retryWake    chan struct{}
	retryStop    chan struct{}
	retryDone    chan struct{}

	queue idleclose.AuditQueue
	obs   idleclose.ObservationBook
}

func (svc *Owner) IdleRoutes(handle func(string, http.HandlerFunc)) {
	handle(assistantwire.RouteAgentIdleArchive, svc.IdleHTTP)
	handle(assistantwire.RouteAgentIdleArchiveAudit, svc.handleAgentIdleArchiveAudit)
}

// Observe adapts the node's session list to the idleclose observation book, supplying the canonical
// machine id and the manager clock. The observation state and reset semantics live in idleclose.ObservationBook.
func (svc *Owner) Observe(machine string, list []proto.Session, connected time.Time) {
	svc.audit.obs.Observe(svc.host.Canonical(machine), list, connected, svc.now())
}

// ResetObservation marks a live session freshly active when a hook event or interaction arrives between pushes.
func (svc *Owner) ResetObservation(machine, sid string) {
	if sid == "" {
		return
	}
	svc.audit.obs.Reset(svc.host.Canonical(machine), sid, svc.now())
}

// verifyLiveIdleObservation resolves the node connection time (a device concern) and delegates the monotonic
// observation check to the idleclose book.
func (svc *Owner) verifyLiveIdleObservation(mid string, raw proto.Session, now time.Time) (elapsed time.Duration, fromConnect bool, verified bool) {
	var connected time.Time
	if devs := svc.host.Connection(); devs != nil {
		connected = devs.ConnectedAt(mid)
	}
	return svc.audit.obs.Verify(svc.host.Canonical(mid), raw, connected, now)
}

// OpenReason reads the same task facts in both final checks. The task
// owner decides whether to reserve a fence with the check.
func (svc *Owner) OpenReason(mid string, candidates []string) string {
	links := agentarchive.SessionLinks(svc.host)
	for _, id := range candidates {
		if open, _, _, _ := links.Link(mid, id); open {
			return "session is linked to an open to-do"
		}
	}
	if svc.HasOpenResponsibleTodo(mid, candidates) {
		return "session is responsible for an open to-do"
	}
	return ""
}

// lockIdleArchiveSession serializes guarded idle-archive operations for one (machine, session) pair
// so concurrent callers cannot race between verification and terminal retirement / archive writes.
func (svc *Owner) lockIdleArchiveSession(ctx context.Context, mid, sid string) (func(), error) {
	key := [2]string{mid, sid}
	for {
		svc.audit.mu.Lock()
		if svc.audit.inFlight == nil {
			svc.audit.inFlight = map[[2]string]chan struct{}{}
		}
		if ch, busy := svc.audit.inFlight[key]; busy {
			svc.audit.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		svc.audit.inFlight[key] = done
		svc.audit.mu.Unlock()
		return func() {
			svc.audit.mu.Lock()
			delete(svc.audit.inFlight, key)
			close(done)
			svc.audit.mu.Unlock()
		}, nil
	}
}

func idleArchiveCaller(r *http.Request) (actor, extID string, isExt, allowed bool) {
	if requestrole.Full(r) {
		if dev := strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader)); dev != "" {
			return "device:" + dev, "", false, true
		}
		return "full", "", false, true
	}
	if r.Header.Get(assistantwire.RoleHeader) == "extension" {
		extID = strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
		if extID == "" {
			return "", "", true, false
		}
		return "extension:" + extID, extID, true, true
	}
	return "", "", false, false
}

func decodeIdleArchiveRequest(r *http.Request) (assistantwire.IdleArchiveRequest, error) {
	var req assistantwire.IdleArchiveRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, idleArchiveMaxBodyBytes+1))
	if err != nil {
		return req, errors.New("could not read request body")
	}
	if len(body) > idleArchiveMaxBodyBytes {
		return req, errors.New("request body is too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("invalid JSON body: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return req, errors.New("unexpected trailing content in JSON body")
	}
	if req.IdleMinutes < idleclose.MinArchiveMinutes || req.IdleMinutes > idleclose.MaxArchiveMinutes {
		return req, fmt.Errorf("idle_minutes must be between %d and %d", idleclose.MinArchiveMinutes, idleclose.MaxArchiveMinutes)
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(req.Reason) > idleclose.MaxArchiveReasonRunes {
		return req, fmt.Errorf("reason must be at most %d characters", idleclose.MaxArchiveReasonRunes)
	}
	if strings.ContainsFunc(req.Reason, func(r rune) bool { return unicode.Is(unicode.Cc, r) }) {
		return req, errors.New("reason must not contain control characters")
	}
	return req, nil
}

func writeIdleArchiveStatusJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// HasPendingInteraction reports an unresolved interaction on one of candidates.
func (svc *Owner) HasPendingInteraction(machineID string, candidateIDs []string) bool {
	for _, ix := range svc.host.PendingInteractions() {
		if ix.MachineID != machineID {
			continue
		}
		if slices.Contains(candidateIDs, ix.SessionID) {
			return true
		}
	}
	return false
}

func (svc *Owner) isOutsideDirectionLead(ctx context.Context, mid string, candidates []string) (bool, error) {
	records, loaded := svc.host.Directions(ctx)
	if !loaded {
		return false, errors.New("could not load directions to verify session safety")
	}
	targetMachine := svc.host.Canonical(mid)
	for _, d := range records {
		if d.EndedAt != nil || d.Outside == nil || d.Outside.SessionID == "" {
			continue
		}
		if d.Outside.MachineID != "" && svc.host.Canonical(d.Outside.MachineID) != targetMachine {
			continue
		}
		if slices.Contains(candidates, d.Outside.SessionID) {
			return true, nil
		}
	}
	return false, nil
}

// HasOpenResponsibleTodo reports a responsible open task on one of candidates.
func (svc *Owner) HasOpenResponsibleTodo(mid string, candidates []string) bool {
	targetMachine := svc.host.Canonical(mid)
	return slices.ContainsFunc(svc.host.ResponsibleSessions(), func(r todobook.SessionRef) bool {
		return r.SessionID != "" && slices.Contains(candidates, r.SessionID) &&
			(r.MachineID == "" || svc.host.Canonical(r.MachineID) == targetMachine)
	})
}

// machineLiveVerified returns true only when mid is currently reachable with a fresh
// live session list from its active node connection (never stale cached m.sessions
// from before a disconnect or during warm-start reconnect grace).
func (svc *Owner) machineLiveVerified(mid string) bool {
	devs := svc.host.Connection()
	if devs == nil {
		return false
	}
	d, ok := devs.Summary(mid)
	if !ok || !d.Reachable {
		return false
	}
	if shown, ok := devs.Shown(mid); ok && (!shown.Listed || !shown.Until.IsZero()) {
		return false
	}
	return true
}

func (svc *Owner) trackIdleArchiveAttempt(id assistantwire.IdleArchiveAuditID) {
	if id == "" {
		return
	}
	b := &svc.audit
	b.mu.Lock()
	b.queue.TrackAttempt(id)
	b.mu.Unlock()
}

func (svc *Owner) untrackIdleArchiveAttempt(id assistantwire.IdleArchiveAuditID) {
	if id == "" {
		return
	}
	b := &svc.audit
	b.mu.Lock()
	b.queue.UntrackAttempt(id)
	b.mu.Unlock()
}

func (svc *Owner) ensureIdleArchiveAuditRecovered(ctx context.Context) error {
	store := svc.host.Store()
	if store == nil {
		return errors.New("no database")
	}
	readCtx, cancel := context.WithTimeout(ctx, agentarchive.Timeout)
	defer cancel()

	b := &svc.audit
	b.mu.Lock()
	if b.loaded && b.recovered {
		b.mu.Unlock()
		return nil
	}
	if !b.loaded {
		var saved []assistantwire.IdleArchiveAuditEntry
		if _, err := store.Setting(readCtx, idleArchiveAuditKey, &saved); err != nil {
			b.mu.Unlock()
			return err
		}
		var savedPending []idleclose.PendingAudit
		if _, err := store.Setting(readCtx, idleArchiveAuditPendingKey, &savedPending); err != nil {
			b.mu.Unlock()
			return err
		}
		b.entries = saved
		b.loaded = true
		if len(savedPending) > 0 {
			b.pendingDirty = true
			finalized := make(map[assistantwire.IdleArchiveAuditID]bool, len(saved))
			for _, e := range saved {
				if e.Outcome != idleArchiveOutcomeCloseAttempted {
					finalized[e.ID] = true
				}
			}
			for _, p := range savedPending {
				if p.Entry.ID == "" || b.queue.PendingIndex(p.Entry.ID) >= 0 {
					continue
				}
				if finalized[p.Entry.ID] {
					p.MirrorOnly = true
				}
				b.queue.Upsert(p)
			}
		}
	}
	var orphans []assistantwire.IdleArchiveAuditEntry
	for _, e := range b.entries {
		if e.Outcome != idleArchiveOutcomeCloseAttempted {
			continue
		}
		if b.queue.ActiveAttempt(e.ID) {
			continue
		}
		if b.queue.PendingIndex(e.ID) >= 0 {
			continue
		}
		orphans = append(orphans, e)
	}
	if len(orphans) == 0 {
		b.recovered = true
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()

	records, err := svc.archives.Records(readCtx)
	if err != nil {
		return err
	}

	b.mu.Lock()
	stillAttempted := make(map[assistantwire.IdleArchiveAuditID]bool, len(b.entries))
	for _, e := range b.entries {
		if e.Outcome == idleArchiveOutcomeCloseAttempted {
			stillAttempted[e.ID] = true
		}
	}
	for _, orphan := range orphans {
		if !stillAttempted[orphan.ID] {
			continue
		}
		if b.queue.ActiveAttempt(orphan.ID) {
			continue
		}
		if b.queue.PendingIndex(orphan.ID) >= 0 {
			continue
		}
		mid, sid := string(orphan.MachineID), string(orphan.SessionID)
		rec, ok := records[archiveread.RuntimeListID(mid, sid)]
		if !ok {
			raw, listed, err := svc.host.ReadNodeSession(mid, sid)
			if err != nil {
				b.mu.Unlock()
				return err
			}
			if listed {
				if alt := archiveread.SessionIDOf(raw); alt != "" && alt != sid {
					rec, ok = records[archiveread.RuntimeListID(mid, alt)]
				}
			}
		}
		reconciled := orphan
		if ok && rec.Archived && !rec.ClosedAt.IsZero() {
			reconciled.Outcome = idleArchiveOutcomeArchivedAndClosed
			reconciled.CloseOutcome = agentarchive.CloseClosed
		} else {
			reconciled.Outcome = idleArchiveOutcomeRefused
			reconciled.RefusalCode = idleArchiveCodeCloseFailed
			reconciled.CloseOutcome = agentarchive.CloseFailed
		}
		b.queue.Upsert(idleclose.PendingAudit{Entry: reconciled})
	}
	b.recovered = true
	b.mu.Unlock()
	return nil
}

func (svc *Owner) ensureIdleArchiveAuditLoaded(ctx context.Context) error {
	if err := svc.ensureIdleArchiveAuditRecovered(ctx); err != nil {
		return err
	}
	b := &svc.audit
	b.mu.Lock()
	needsRetry := len(b.queue.Pending()) > 0 || b.pendingDirty
	b.mu.Unlock()
	if needsRetry {
		svc.ensureIdleArchiveAuditRetryRunning()
	}
	return nil
}

func (svc *Owner) mirrorIdleArchivePluginAudit(ctx context.Context, entry assistantwire.IdleArchiveAuditEntry) error {
	store := svc.host.Store()
	extAudit, ok := store.(extensionAuditWriter)
	if !ok {
		return nil
	}
	plugin := entry.Extension
	if plugin == "" {
		plugin = idleArchiveAuditCorePlugin
	}
	action := idleArchiveAuditActionSuccess
	if entry.Outcome == idleArchiveOutcomeRefused {
		action = idleArchiveAuditActionRefused
	}
	detail := idleArchivePluginAuditDetail{
		AuditID:             entry.ID,
		MachineID:           entry.MachineID,
		SessionID:           entry.SessionID,
		IdleMinutes:         entry.IdleMinutes,
		CloseTerminal:       entry.CloseTerminal,
		Outcome:             entry.Outcome,
		ObservedIdleSeconds: entry.ObservedIdleSeconds,
		RefusalCode:         entry.RefusalCode,
		CloseOutcome:        entry.CloseOutcome,
		Reason:              entry.Reason,
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		svc.host.Logf("idle archive plugin_audit marshal: %v", err)
		return err
	}
	if err := extAudit.AddExtensionAudit(ctx, plugin, action, entry.Actor, raw); err != nil {
		svc.host.Logf("idle archive plugin_audit: %v", err)
		return err
	}
	return nil
}

func (svc *Owner) settleMirroredIdleArchivePending(ctx context.Context, saved []assistantwire.IdleArchiveAuditEntry, mirrored []assistantwire.IdleArchiveAuditEntry) bool {
	store := svc.host.Store()
	b := &svc.audit
	b.mu.Lock()
	pending := b.queue.Pending()
	remaining := pending[:0]
	for _, cur := range pending {
		done := false
		for _, m := range mirrored {
			if idleclose.AuditEntrySameOutcome(cur.Entry, m) {
				done = true
				break
			}
		}
		if done {
			continue
		}
		if !cur.MirrorOnly {
			for _, s := range saved {
				if idleclose.AuditEntrySameOutcome(cur.Entry, s) {
					cur.MirrorOnly = true
					break
				}
			}
		}
		remaining = append(remaining, cur)
	}
	b.queue.SetPending(remaining)
	nextPending := slices.Clone(b.queue.Pending())
	dirty := b.pendingDirty || len(nextPending) > 0
	b.mu.Unlock()

	if !dirty || store == nil {
		return true
	}
	if err := store.PutSetting(ctx, idleArchiveAuditPendingKey, nextPending); err != nil {
		svc.host.Logf("idle archive audit pending update: %v", err)
		b.mu.Lock()
		b.pendingDirty = true
		b.mu.Unlock()
		return false
	}
	b.mu.Lock()
	if len(b.queue.Pending()) == 0 {
		b.pendingDirty = false
	}
	b.mu.Unlock()
	return true
}

// persistIdleArchiveAuditEntry writes entry (appending new or updating an existing ID) to sessions.idle_archive_audit
// alongside any queued retry finalizations. When mirrorPlugin is true, entry is also mirrored to plugin_audit on success.
func (svc *Owner) persistIdleArchiveAuditEntry(ctx context.Context, entry assistantwire.IdleArchiveAuditEntry, mirrorPlugin bool) (assistantwire.IdleArchiveAuditID, bool) {
	if entry.ID == "" {
		entry.ID = assistantwire.IdleArchiveAuditID("ia_" + randomHex(8))
	}
	if entry.At.IsZero() {
		entry.At = svc.now().UTC()
	}
	store := svc.host.Store()
	if store == nil {
		return "", false
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentarchive.Timeout)
	defer cancel()

	if err := svc.ensureIdleArchiveAuditRecovered(writeCtx); err != nil {
		svc.host.Logf("idle archive audit load: %v", err)
		return "", false
	}

	var pendingSnap []idleclose.PendingAudit
	var savedEntries []assistantwire.IdleArchiveAuditEntry
	persisted := false
	b := &svc.audit
	b.mu.Lock()
	pendingSnap = slices.Clone(b.queue.Pending())
	for _, p := range pendingSnap {
		if !p.MirrorOnly {
			savedEntries = append(savedEntries, p.Entry)
		}
	}
	next := idleclose.MergeAuditEntries(b.entries, savedEntries, &entry)
	if err := store.PutSetting(writeCtx, idleArchiveAuditKey, next); err != nil {
		svc.host.Logf("idle archive audit save: %v", err)
	} else {
		b.entries = next
		persisted = true
	}
	b.mu.Unlock()

	if !persisted {
		return "", false
	}
	var mirrored []assistantwire.IdleArchiveAuditEntry
	for _, p := range pendingSnap {
		if p.Entry.ID == entry.ID {
			continue
		}
		if err := svc.mirrorIdleArchivePluginAudit(writeCtx, p.Entry); err == nil {
			mirrored = append(mirrored, p.Entry)
		}
	}
	if mirrorPlugin {
		if err := svc.mirrorIdleArchivePluginAudit(writeCtx, entry); err == nil {
			mirrored = append(mirrored, entry)
		} else {
			svc.enqueueIdleArchiveAuditMirrorRetry(entry)
		}
	}
	if len(pendingSnap) > 0 {
		if !svc.settleMirroredIdleArchivePending(writeCtx, append(savedEntries, entry), mirrored) {
			svc.ensureIdleArchiveAuditRetryRunning()
		}
	}
	return entry.ID, true
}

// recordIdleArchiveAudit durably appends entry to sessions.idle_archive_audit (bounded to 500
// newest entries) and mirrors metadata to plugin_audit when supported. On persistence failure
// it returns ("", false) so callers never expose a dangling audit_id absent from storage.
func (svc *Owner) recordIdleArchiveAudit(ctx context.Context, entry assistantwire.IdleArchiveAuditEntry) (assistantwire.IdleArchiveAuditID, bool) {
	return svc.persistIdleArchiveAuditEntry(ctx, entry, true)
}

// recordIdleArchiveAuditAttempt durably writes the pre-close write-ahead attempt record to sessions.idle_archive_audit
// before any irreversible terminal close. Finalization updates this record in place and writes the plugin_audit row.
func (svc *Owner) recordIdleArchiveAuditAttempt(ctx context.Context, entry assistantwire.IdleArchiveAuditEntry) (assistantwire.IdleArchiveAuditID, bool) {
	return svc.persistIdleArchiveAuditEntry(ctx, entry, false)
}

// finalizeIdleArchiveAudit updates an already-persisted close attempt record in place with the final outcome and
// mirrors the finalized record to plugin_audit.
func (svc *Owner) finalizeIdleArchiveAudit(ctx context.Context, entry assistantwire.IdleArchiveAuditEntry) bool {
	_, ok := svc.persistIdleArchiveAuditEntry(ctx, entry, true)
	return ok
}

func (svc *Owner) enqueueIdleArchiveAuditPending(item idleclose.PendingAudit) {
	b := &svc.audit
	b.mu.Lock()
	b.queue.Upsert(item)
	pendingSnap := slices.Clone(b.queue.Pending())
	b.mu.Unlock()

	if store := svc.host.Store(); store != nil {
		writeCtx, cancel := context.WithTimeout(context.Background(), agentarchive.Timeout)
		err := store.PutSetting(writeCtx, idleArchiveAuditPendingKey, pendingSnap)
		cancel()
		if err != nil {
			svc.host.Logf("idle archive audit pending save: %v", err)
		} else {
			b.mu.Lock()
			b.pendingDirty = true
			b.mu.Unlock()
		}
	}
	svc.ensureIdleArchiveAuditRetryRunning()
}

func (svc *Owner) enqueueIdleArchiveAuditRetry(entry assistantwire.IdleArchiveAuditEntry) {
	svc.enqueueIdleArchiveAuditPending(idleclose.PendingAudit{Entry: entry})
}

func (svc *Owner) enqueueIdleArchiveAuditMirrorRetry(entry assistantwire.IdleArchiveAuditEntry) {
	svc.enqueueIdleArchiveAuditPending(idleclose.PendingAudit{Entry: entry, MirrorOnly: true})
}

func (svc *Owner) ensureIdleArchiveAuditRetryRunning() {
	b := &svc.audit
	b.mu.Lock()
	if b.retryWake == nil {
		b.retryWake = make(chan struct{}, 1)
	}
	select {
	case b.retryWake <- struct{}{}:
	default:
	}
	if !b.retryRunning {
		b.retryRunning = true
		b.retryStop = make(chan struct{})
		b.retryDone = make(chan struct{})
		stopCh, doneCh := b.retryStop, b.retryDone
		b.mu.Unlock()
		go svc.runIdleArchiveAuditRetry(stopCh, doneCh)
		return
	}
	b.mu.Unlock()
}

func (svc *Owner) StopRetry() {
	b := &svc.audit
	b.mu.Lock()
	stopCh := b.retryStop
	doneCh := b.retryDone
	running := b.retryRunning
	if running && stopCh != nil {
		b.retryStop = nil
		close(stopCh)
	}
	b.mu.Unlock()
	if running && doneCh != nil {
		<-doneCh
	}
}

// RecoverAudit scans persisted pending finalizations and orphaned close_attempted records on manager
// startup, finalizing them and mirroring plugin_audit. If storage is temporarily unavailable, it arms the
// background retry worker so recovery completes automatically once storage returns.
func (svc *Owner) RecoverAudit(ctx context.Context) {
	if svc.host.Store() == nil {
		return
	}
	if !svc.flushIdleArchiveAuditRetries(ctx) {
		svc.ensureIdleArchiveAuditRetryRunning()
	}
}

func (svc *Owner) flushIdleArchiveAuditRetries(ctx context.Context) bool {
	store := svc.host.Store()
	if store == nil {
		return false
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentarchive.Timeout)
	defer cancel()

	if err := svc.ensureIdleArchiveAuditRecovered(writeCtx); err != nil {
		svc.host.Logf("idle archive audit retry recover: %v", err)
		return false
	}

	b := &svc.audit
	b.mu.Lock()
	if len(b.queue.Pending()) == 0 {
		dirty := b.pendingDirty
		b.mu.Unlock()
		if dirty {
			if err := store.PutSetting(writeCtx, idleArchiveAuditPendingKey, []idleclose.PendingAudit{}); err != nil {
				svc.host.Logf("idle archive audit pending clear: %v", err)
				return false
			}
			b.mu.Lock()
			if len(b.queue.Pending()) == 0 {
				b.pendingDirty = false
			}
			b.mu.Unlock()
		}
		return true
	}
	pendingSnap := slices.Clone(b.queue.Pending())
	var toSave []assistantwire.IdleArchiveAuditEntry
	for _, p := range pendingSnap {
		if !p.MirrorOnly {
			toSave = append(toSave, p.Entry)
		}
	}
	if len(toSave) > 0 {
		next := idleclose.MergeAuditEntries(b.entries, toSave, nil)
		if err := store.PutSetting(writeCtx, idleArchiveAuditKey, next); err != nil {
			b.mu.Unlock()
			svc.host.Logf("idle archive audit retry save: %v", err)
			return false
		}
		b.entries = next
	}
	b.mu.Unlock()

	var mirrored []assistantwire.IdleArchiveAuditEntry
	allMirrored := true
	for _, p := range pendingSnap {
		if err := svc.mirrorIdleArchivePluginAudit(writeCtx, p.Entry); err != nil {
			allMirrored = false
			continue
		}
		mirrored = append(mirrored, p.Entry)
	}
	settled := svc.settleMirroredIdleArchivePending(writeCtx, toSave, mirrored)
	return allMirrored && settled
}

func (svc *Owner) runIdleArchiveAuditRetry(stopCh, doneCh chan struct{}) {
	defer close(doneCh)
	b := &svc.audit
	b.mu.Lock()
	interval := svc.retryBase()
	wake := b.retryWake
	b.mu.Unlock()
	if interval <= 0 {
		interval = idleArchiveAuditRetryBase
	}
	wait := interval
	timer := time.NewTimer(wait)
	defer timer.Stop()
	runDone := svc.host.RunCtx().Done()
	for {
		select {
		case <-stopCh:
			b.mu.Lock()
			if b.retryDone == doneCh {
				b.retryRunning = false
			}
			b.mu.Unlock()
			return
		case <-runDone:
			b.mu.Lock()
			if b.retryDone == doneCh {
				b.retryRunning = false
			}
			b.mu.Unlock()
			return
		case <-wake:
			wait = interval
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(wait)
		case <-timer.C:
			if svc.flushIdleArchiveAuditRetries(context.Background()) {
				b.mu.Lock()
				if len(b.queue.Pending()) == 0 && !b.pendingDirty && b.recovered {
					if b.retryDone == doneCh {
						b.retryRunning = false
					}
					b.mu.Unlock()
					return
				}
				b.mu.Unlock()
				wait = interval
			} else if wait < idleArchiveAuditRetryMax {
				wait = min(wait*2, idleArchiveAuditRetryMax)
			}
			timer.Reset(wait)
		}
	}
}

func (svc *Owner) loadIdleArchiveAudit(ctx context.Context) ([]assistantwire.IdleArchiveAuditEntry, error) {
	if err := svc.ensureIdleArchiveAuditLoaded(ctx); err != nil {
		return nil, err
	}
	svc.flushIdleArchiveAuditRetries(ctx)
	svc.audit.mu.Lock()
	defer svc.audit.mu.Unlock()
	out := make([]assistantwire.IdleArchiveAuditEntry, len(svc.audit.entries))
	copy(out, svc.audit.entries)
	return out, nil
}

type idleArchiveEvaluation struct {
	row       proto.Session
	raw       proto.Session
	listed    bool
	offline   bool
	obsSec    int64
	notFound  bool
	storage   error
	refuse    string
	refuseMsg string
	refuseObs *int64
}

func (svc *Owner) evaluateIdleArchiveTarget(ctx context.Context, mid, sid string, isExt bool, idleMinutes int) idleArchiveEvaluation {
	list, _, err := svc.archives.Inventory(ctx, mid)
	if err != nil {
		return idleArchiveEvaluation{storage: err}
	}
	var row proto.Session
	found := false
	for _, s := range list {
		if s.SessionID == sid {
			row = s
			row.MachineID = mid
			found = true
			break
		}
	}
	raw, listed, err := svc.host.ReadNodeSession(mid, sid)
	if err != nil {
		return idleArchiveEvaluation{storage: err}
	}
	if !listed && found && row.SessionID != sid {
		raw, listed, err = svc.host.ReadNodeSession(mid, row.SessionID)
		if err != nil {
			return idleArchiveEvaluation{storage: err}
		}
	}

	// Never reveal or act on a session in a privacy space hidden from this extension.
	if isExt && ((found && svc.host.ExtensionHides(ctx, spacework.RunSpace(row))) || (listed && svc.host.ExtensionHides(ctx, spacework.RunSpace(raw)))) {
		return idleArchiveEvaluation{notFound: true}
	}
	// Unknown sessions return 404 before any protection check so arbitrary IDs cannot probe
	// main, cfg.Leaders, or outside directions on another machine or hidden space.
	if !found {
		return idleArchiveEvaluation{notFound: true}
	}

	main := svc.host.MainConversationID(ctx)
	candidates := idleclose.CandidateIDs(sid, row, found, raw, listed)

	// 1. Hard-refuse main conversation, direction leads (including outside directions), and assistant conversations.
	if main != "" && slices.Contains(candidates, main) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeMainConversation, refuseMsg: "the main Persona conversation cannot be archived by idle archive"}
	}
	for _, id := range candidates {
		if svc.host.Leader(ctx, id) {
			return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeDirectionLead, refuseMsg: "a direction lead conversation cannot be archived by idle archive"}
		}
	}
	outsideLead, err := svc.isOutsideDirectionLead(ctx, mid, candidates)
	if err != nil {
		return idleArchiveEvaluation{storage: err}
	}
	if outsideLead {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeDirectionLead, refuseMsg: "a direction lead conversation cannot be archived by idle archive"}
	}
	if row.Assistant || (listed && raw.Assistant) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeAssistantConversation, refuseMsg: "Persona assistant conversations cannot be archived by idle archive"}
	}

	// 2. Hard-refuse sessions with unresolved cards / pending interactions.
	if idleclose.HasUnresolvedCard(row) || (listed && idleclose.HasUnresolvedCard(raw)) || svc.HasPendingInteraction(mid, candidates) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeUnresolvedInteraction, refuseMsg: "session has an unresolved card or pending interaction"}
	}

	// 3. Hard-refuse external-tool-owned sessions (including offline desktop app sessions) and subagent rows.
	if idleclose.IsExternalOrDesktop(row) || (listed && idleclose.IsExternalOrDesktop(raw)) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeExternalSession, refuseMsg: "sessions owned by an external tool cannot be archived by idle archive"}
	}
	if row.IsSubagent || (listed && raw.IsSubagent) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeSubagentSession, refuseMsg: "subagent rows cannot be archived independently by idle archive"}
	}

	// 4. Hard-refuse unverified live sessions (offline/disconnected computer or stale warm-start cache)
	// and any working, busy, wake-pending, or unrecognized/unknown-status live session.
	offline := idleclose.IsConfirmedOffline(row, raw, listed)
	if !offline {
		if !listed || !svc.machineLiveVerified(mid) {
			return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeSessionUnverified, refuseMsg: "live session state could not be verified on its computer"}
		}
	}
	if idleclose.BusyForIdleArchive(row) || (listed && idleclose.BusyForIdleArchive(raw)) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeSessionBusy, refuseMsg: "session is working, starting, has background work, queued input, a loop, or running servers"}
	}
	if !offline && (!idleclose.LiveStatusSafe(row) || !idleclose.LiveStatusSafe(raw)) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeSessionUnverified, refuseMsg: "live session status is unknown or unverified"}
	}

	// 5. Hard-refuse sessions linked to an open to-do (agents, activeBySession, or external Responsible session).
	links := agentarchive.SessionLinks(svc.host)
	var lastDone time.Time
	for _, id := range candidates {
		open, _, _, doneAt := links.Link(mid, id)
		if open {
			return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeOpenTodo, refuseMsg: "session is linked to an open to-do"}
		}
		if doneAt.After(lastDone) {
			lastDone = doneAt
		}
	}
	if svc.HasOpenResponsibleTodo(mid, candidates) {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeOpenTodo, refuseMsg: "session is responsible for an open to-do"}
	}

	// 6. Strictly verify idle duration > idle_minutes.
	// Live sessions additionally require manager-local monotonic continuous inactivity observation on the current node
	// connection so cross-machine wall-clock skew or freshly established connections cannot forge long inactivity.
	lastActivity := row.UpdatedAt
	if listed && raw.UpdatedAt.After(lastActivity) {
		lastActivity = raw.UpdatedAt
	}
	if lastActivity.IsZero() {
		return idleArchiveEvaluation{row: row, refuse: idleArchiveCodeIdleUnverified, refuseMsg: "session idle duration cannot be verified because last activity time is missing"}
	}
	localReset := lastDone
	// Only clamp forward by ArchiveChangedAt for restored (!row.Archived) sessions so a freshly
	// restored session gets a full grace period, while already-archived retries remain idempotent.
	if !row.Archived && row.ArchiveChangedAt != nil && row.ArchiveChangedAt.After(localReset) {
		localReset = *row.ArchiveChangedAt
	}
	if localReset.After(lastActivity) {
		lastActivity = localReset
	}

	now := svc.now()
	wallObserved := now.UTC().Sub(lastActivity)
	threshold := time.Duration(idleMinutes) * time.Minute

	if offline {
		obsSec := int64(wallObserved.Seconds())
		if wallObserved <= threshold {
			return idleArchiveEvaluation{
				row:       row,
				refuse:    idleArchiveCodeNotIdleLongEnough,
				refuseMsg: fmt.Sprintf("session has only been idle for %ds; requires strictly more than %d minute(s)", max(obsSec, 0), idleMinutes),
				refuseObs: &obsSec,
			}
		}
		return idleArchiveEvaluation{row: row, raw: raw, listed: listed, offline: true, obsSec: obsSec}
	}

	localObs, fromConnect, verified := svc.verifyLiveIdleObservation(mid, raw, now)
	if !verified {
		if wallObserved <= threshold {
			obsSec := int64(wallObserved.Seconds())
			return idleArchiveEvaluation{
				row:       row,
				refuse:    idleArchiveCodeNotIdleLongEnough,
				refuseMsg: fmt.Sprintf("session has only been idle for %ds; requires strictly more than %d minute(s)", max(obsSec, 0), idleMinutes),
				refuseObs: &obsSec,
			}
		}
		zero := int64(0)
		return idleArchiveEvaluation{
			row:       row,
			refuse:    idleArchiveCodeIdleUnverified,
			refuseMsg: fmt.Sprintf("live session inactivity has not been continuously observed on the current computer connection; requires strictly more than %d minute(s) of local observation", idleMinutes),
			refuseObs: &zero,
		}
	}
	if !localReset.IsZero() {
		if sinceLocalReset := now.UTC().Sub(localReset); sinceLocalReset < localObs {
			localObs = sinceLocalReset
		}
	}
	effective := min(localObs, wallObserved)
	obsSec := int64(effective.Seconds())
	if effective <= threshold {
		if localObs <= threshold && wallObserved > threshold && fromConnect {
			return idleArchiveEvaluation{
				row:       row,
				refuse:    idleArchiveCodeIdleUnverified,
				refuseMsg: fmt.Sprintf("live session has only been observed idle on the current computer connection for %ds; requires strictly more than %d minute(s) of continuous local observation", max(obsSec, 0), idleMinutes),
				refuseObs: &obsSec,
			}
		}
		return idleArchiveEvaluation{
			row:       row,
			refuse:    idleArchiveCodeNotIdleLongEnough,
			refuseMsg: fmt.Sprintf("session has only been idle for %ds; requires strictly more than %d minute(s)", max(obsSec, 0), idleMinutes),
			refuseObs: &obsSec,
		}
	}

	return idleArchiveEvaluation{row: row, raw: raw, listed: listed, offline: false, obsSec: obsSec}
}

func (svc *Owner) reverifyBeforeIrreversibleClose(ctx context.Context, mid, sid string, isExt bool, idleMinutes int, st agentarchive.Stage) (idleArchiveEvaluation, func()) {
	check := func() idleArchiveEvaluation {
		ev := svc.evaluateIdleArchiveTarget(ctx, mid, sid, isExt, idleMinutes)
		if ev.storage != nil || ev.notFound || ev.refuse != "" {
			return ev
		}
		current, err := svc.archives.StageCurrent(ctx, st)
		if err != nil {
			return idleArchiveEvaluation{storage: err}
		}
		if !current {
			return idleArchiveEvaluation{row: ev.row, refuse: idleArchiveCodeSessionUnverified, refuseMsg: "session archive state changed before closing terminal"}
		}
		return ev
	}
	ev := check()
	if ev.storage != nil || ev.notFound || ev.refuse != "" || ev.offline {
		return ev, nil
	}
	candidates := idleclose.CandidateIDs(sid, ev.row, true, ev.raw, ev.listed)
	releaseFence, openMsg, ok := svc.host.ReserveIdleClose(mid, candidates)
	if !ok {
		return idleArchiveEvaluation{row: ev.row, refuse: idleArchiveCodeOpenTodo, refuseMsg: openMsg}, nil
	}
	// Re-check all protection, direction, interaction, and monotonic idle conditions with the close fence held.
	ev2 := check()
	if ev2.storage != nil || ev2.notFound || ev2.refuse != "" || ev2.offline {
		releaseFence()
		return ev2, nil
	}
	return ev2, releaseFence
}

func (svc *Owner) reverifyBeforeArchiveOnlyCommit(ctx context.Context, mid, sid string, isExt bool, idleMinutes int, st agentarchive.Stage) idleArchiveEvaluation {
	ev := svc.evaluateIdleArchiveTarget(ctx, mid, sid, isExt, idleMinutes)
	if ev.storage != nil || ev.notFound || ev.refuse != "" {
		return ev
	}
	candidates := idleclose.CandidateIDs(sid, ev.row, true, ev.raw, ev.listed)
	if openMsg := svc.host.CheckOpen(mid, candidates); openMsg != "" {
		return idleArchiveEvaluation{row: ev.row, refuse: idleArchiveCodeOpenTodo, refuseMsg: openMsg}
	}
	current, err := svc.archives.StageCurrent(ctx, st)
	if err != nil {
		return idleArchiveEvaluation{storage: err}
	}
	if !current {
		return idleArchiveEvaluation{row: ev.row, refuse: idleArchiveCodeSessionUnverified, refuseMsg: "session archive state changed before committing archive"}
	}
	return ev
}

func (svc *Owner) IdleHTTP(w http.ResponseWriter, r *http.Request) {
	actor, extID, isExt, allowed := idleArchiveCaller(r)
	if !allowed {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-agent_archives.forbidden"))
		return
	}
	req, err := decodeIdleArchiveRequest(r)
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	closeTerminal := req.CloseTerminal.ShouldClose()

	ctx := r.Context()
	if isExt {
		ctx = svc.host.WithExtensionReader(ctx, extID)
	}
	idleAction := proto.ArchiveActionIdleArchive
	if closeTerminal {
		idleAction = proto.ArchiveActionIdleClose
	}
	idleSrc := &proto.ArchiveSource{
		Kind:   proto.ArchiveSourceIdleAPI,
		Action: idleAction,
		Reason: textfmt.Clip(req.Reason, 200),
	}
	if isExt {
		idleSrc.Extension = extID
	} else {
		idleSrc.Client = idleclose.ClientPlatformFromRequest(r, textfmt.Clip)
		idleSrc.Device = textfmt.Clip(strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader)), 128)
	}
	ctx = idleclose.WithArchiveSource(ctx, idleSrc)
	if svc.host.Store() == nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "no_database", errors.New("archive audit storage is unavailable"))
		return
	}
	if err := svc.host.EnsureTodosLoaded(ctx); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "todos_unavailable", errors.New("could not load open tasks to verify session safety"))
		return
	}
	if err := svc.ensureIdleArchiveAuditLoaded(ctx); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", errors.New("could not load idle archive audit storage"))
		return
	}

	mid := r.PathValue("mid")
	sid := strings.TrimSpace(r.PathValue("sid"))
	m, ok := svc.host.Machine(mid)
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	mid = m

	unlock, err := svc.lockIdleArchiveSession(ctx, mid, sid)
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "request_cancelled", err)
		return
	}
	defer unlock()

	refuse := func(status int, code, msg string, obsSec *int64, closeOutcome string) {
		auditID, persisted := svc.recordIdleArchiveAudit(ctx, assistantwire.IdleArchiveAuditEntry{
			Actor:               actor,
			Extension:           extID,
			MachineID:           wireids.MachineID(mid),
			SessionID:           wireids.SessionID(sid),
			IdleMinutes:         req.IdleMinutes,
			ObservedIdleSeconds: obsSec,
			CloseTerminal:       closeTerminal,
			Outcome:             idleArchiveOutcomeRefused,
			RefusalCode:         code,
			CloseOutcome:        closeOutcome,
			Reason:              req.Reason,
		})
		resp := assistantwire.IdleArchiveRefusalResponse{
			Message:        msg,
			Code:           code,
			AuditPersisted: persisted,
			CloseOutcome:   closeOutcome,
		}
		if persisted && auditID != "" {
			resp.AuditID = auditID
		}
		writeIdleArchiveStatusJSON(w, status, resp)
	}

	ev := svc.evaluateIdleArchiveTarget(ctx, mid, sid, isExt, req.IdleMinutes)
	if ev.storage != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "storage_unavailable", ev.storage)
		return
	}
	if ev.notFound {
		apierr.Write(w, http.StatusNotFound, i18n.Err("hub-deleted_sessions.unknown"))
		return
	}
	if ev.refuse != "" {
		refuse(http.StatusConflict, ev.refuse, ev.refuseMsg, ev.refuseObs, "")
		return
	}

	row := ev.row
	obsSec := ev.obsSec

	// 7. Idempotent already-archived path:
	// - Already archived and offline (whether close_terminal is true or false), OR
	// - Already archived and caller asked for archive-only (close_terminal == false).
	if row.Archived && (ev.offline || !closeTerminal) {
		closeOutcome := ""
		var closeRes *assistantwire.IdleArchiveCloseResult
		if closeTerminal {
			closeOutcome = agentarchive.CloseNotRunning
			closeRes = &assistantwire.IdleArchiveCloseResult{Closed: false, Outcome: agentarchive.CloseNotRunning}
		}
		auditID, persisted := svc.recordIdleArchiveAudit(ctx, assistantwire.IdleArchiveAuditEntry{
			Actor:               actor,
			Extension:           extID,
			MachineID:           wireids.MachineID(mid),
			SessionID:           wireids.SessionID(row.SessionID),
			IdleMinutes:         req.IdleMinutes,
			ObservedIdleSeconds: &obsSec,
			CloseTerminal:       closeTerminal,
			Outcome:             idleclose.OutcomeAlreadyArchived,
			CloseOutcome:        closeOutcome,
			Reason:              req.Reason,
		})
		apierr.WriteJSON(w, assistantwire.IdleArchiveResponse{
			OK:                  true,
			Archived:            true,
			AlreadyArchived:     true,
			ObservedIdleSeconds: obsSec,
			Close:               closeRes,
			AuditID:             auditID,
			AuditPersisted:      persisted,
		})
		return
	}

	// 8. Perform guarded archive (+ fail-closed terminal close when requested).
	if closeTerminal {
		if ev.offline {
			st, err := svc.archives.StageIdle(ctx, row, false)
			if err != nil {
				refuse(http.StatusInternalServerError, "archive_failed", err.Error(), &obsSec, "")
				return
			}
			reEv := svc.reverifyBeforeArchiveOnlyCommit(ctx, mid, sid, isExt, req.IdleMinutes, st)
			if reEv.storage != nil || reEv.notFound || reEv.refuse != "" {
				if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
					svc.host.Logf("idle archive %s/%s: rollback offline archive after reverify failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
				}
				svc.host.PublishList(row.MachineID)
				if reEv.storage != nil {
					apierr.WriteCode(w, http.StatusServiceUnavailable, "storage_unavailable", reEv.storage)
				} else if reEv.notFound {
					apierr.Write(w, http.StatusNotFound, i18n.Err("hub-deleted_sessions.unknown"))
				} else {
					refuse(http.StatusConflict, reEv.refuse, reEv.refuseMsg, reEv.refuseObs, "")
				}
				return
			}
			row.ArchiveChangedAt = archiveread.ChangedAt(st.ChangedAt())
			closeRes := &assistantwire.IdleArchiveCloseResult{Closed: false, Outcome: agentarchive.CloseNotRunning}
			auditID, persisted := svc.recordIdleArchiveAudit(ctx, assistantwire.IdleArchiveAuditEntry{
				Actor:               actor,
				Extension:           extID,
				MachineID:           wireids.MachineID(mid),
				SessionID:           wireids.SessionID(row.SessionID),
				IdleMinutes:         req.IdleMinutes,
				ObservedIdleSeconds: &obsSec,
				CloseTerminal:       true,
				Outcome:             idleclose.OutcomeArchivedNotRunning,
				CloseOutcome:        agentarchive.CloseNotRunning,
				Reason:              req.Reason,
			})
			if !persisted {
				if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
					svc.host.Logf("idle archive %s/%s: rollback offline archive after audit failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
				}
				svc.host.PublishList(row.MachineID)
				apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", errors.New("could not persist idle archive audit entry"))
				return
			}
			if reEv.row.UpdatedAt.After(row.UpdatedAt) {
				row.UpdatedAt = reEv.row.UpdatedAt
			}
			svc.host.MarkRead(ctx, row)
			svc.archives.NativeWanted(st.Snapshot(), true)
			svc.host.PublishList(row.MachineID)
			apierr.WriteJSON(w, assistantwire.IdleArchiveResponse{
				OK:                  true,
				Archived:            true,
				ObservedIdleSeconds: obsSec,
				Close:               closeRes,
				AuditID:             auditID,
				AuditPersisted:      persisted,
			})
			return
		}

		// Live session close:
		// 1. Stage provisional ClosedAt fence before calling the node (so exit-transcript writes cannot unarchive mid-close).
		// 2. Re-verify open to-dos and all protection/idle guards under the shared session close fence before any close.
		// 3. Durably persist the write-ahead attempt audit record BEFORE calling the node; abort & rollback if write fails.
		// 4. Call node retire with activity version/pane guard so concurrent node activity is refused cleanly.
		// 5. Finalize the audit entry with the terminal outcome; if post-close update fails, queue durable retry and return 503.
		wasArchived := row.Archived
		st, err := svc.archives.StageIdle(ctx, row, true)
		if err != nil {
			refuse(http.StatusInternalServerError, "archive_failed", err.Error(), &obsSec, "")
			return
		}
		row.ArchiveChangedAt = archiveread.ChangedAt(st.ChangedAt())

		reEv, releaseFence := svc.reverifyBeforeIrreversibleClose(ctx, mid, sid, isExt, req.IdleMinutes, st)
		if releaseFence != nil {
			defer releaseFence()
		}
		if reEv.storage != nil || reEv.notFound || reEv.refuse != "" {
			if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
				svc.host.Logf("idle archive %s/%s: rollback provisional archive after reverify: %v", mid, textfmt.Short(row.SessionID), rbErr)
			}
			svc.host.PublishList(row.MachineID)
			if reEv.storage != nil {
				apierr.WriteCode(w, http.StatusServiceUnavailable, "storage_unavailable", reEv.storage)
			} else if reEv.notFound {
				apierr.Write(w, http.StatusNotFound, i18n.Err("hub-deleted_sessions.unknown"))
			} else {
				refuse(http.StatusConflict, reEv.refuse, reEv.refuseMsg, reEv.refuseObs, "")
			}
			return
		}
		obsSec = reEv.obsSec
		if reEv.row.UpdatedAt.After(row.UpdatedAt) {
			row.UpdatedAt = reEv.row.UpdatedAt
		}

		// If the session went offline while staging the archive record, commit as offline without calling the node.
		if reEv.offline {
			closeRes := &assistantwire.IdleArchiveCloseResult{Closed: false, Outcome: agentarchive.CloseNotRunning}
			auditID, persisted := svc.recordIdleArchiveAudit(ctx, assistantwire.IdleArchiveAuditEntry{
				Actor:               actor,
				Extension:           extID,
				MachineID:           wireids.MachineID(mid),
				SessionID:           wireids.SessionID(row.SessionID),
				IdleMinutes:         req.IdleMinutes,
				ObservedIdleSeconds: &obsSec,
				CloseTerminal:       true,
				Outcome:             idleclose.OutcomeArchivedNotRunning,
				CloseOutcome:        agentarchive.CloseNotRunning,
				Reason:              req.Reason,
			})
			if !persisted {
				if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
					svc.host.Logf("idle archive %s/%s: rollback archive after audit failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
				}
				svc.host.PublishList(row.MachineID)
				apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", errors.New("could not persist idle archive audit entry"))
				return
			}
			if _, err := svc.archives.CompleteClose(ctx, row, time.Now().UTC(), true); err != nil {
				svc.host.Logf("idle archive %s/%s: note offline close: %v", row.MachineID, textfmt.Short(row.SessionID), err)
				svc.archives.RetryNativeArchiveClosed(ctx, row)
			}
			svc.host.PublishList(row.MachineID)
			apierr.WriteJSON(w, assistantwire.IdleArchiveResponse{
				OK:                  true,
				Archived:            true,
				AlreadyArchived:     wasArchived,
				ObservedIdleSeconds: obsSec,
				Close:               closeRes,
				AuditID:             auditID,
				AuditPersisted:      persisted,
			})
			return
		}

		attemptEntry := assistantwire.IdleArchiveAuditEntry{
			ID:                  assistantwire.IdleArchiveAuditID("ia_" + randomHex(8)),
			At:                  svc.now().UTC(),
			Actor:               actor,
			Extension:           extID,
			MachineID:           wireids.MachineID(mid),
			SessionID:           wireids.SessionID(row.SessionID),
			IdleMinutes:         req.IdleMinutes,
			ObservedIdleSeconds: &obsSec,
			CloseTerminal:       true,
			Outcome:             idleArchiveOutcomeCloseAttempted,
			Reason:              req.Reason,
		}
		svc.trackIdleArchiveAttempt(attemptEntry.ID)
		defer svc.untrackIdleArchiveAttempt(attemptEntry.ID)
		auditID, attemptPersisted := svc.recordIdleArchiveAuditAttempt(ctx, attemptEntry)
		if !attemptPersisted {
			if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
				svc.host.Logf("idle archive %s/%s: rollback provisional archive after attempt audit failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
			}
			svc.host.PublishList(row.MachineID)
			apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", errors.New("could not persist idle archive audit attempt before closing terminal"))
			return
		}
		attemptEntry.ID = auditID

		guard := agentarchive.ActivityGuard(reEv.raw.Rev, true, reEv.raw.UpdatedAt.UTC(), reEv.raw.PaneID)
		res := svc.archives.RetireGuarded(ctx, row, guard)
		if res.Outcome() != agentarchive.CloseClosed && res.Outcome() != agentarchive.CloseNotRunning {
			if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
				svc.host.Logf("idle archive %s/%s: rollback provisional archive: %v", mid, textfmt.Short(row.SessionID), rbErr)
			}
			svc.host.PublishList(row.MachineID)
			status := http.StatusBadGateway
			code := idleArchiveCodeCloseFailed
			msg := "could not close idle session terminal"
			switch res.Outcome() {
			case agentarchive.CloseRefused:
				status = http.StatusConflict
				code = idleArchiveCodeCloseRefused
				msg = "node refused to close session terminal"
			case agentarchive.CloseOffline:
				status = http.StatusServiceUnavailable
				code = idleclose.CodeCloseOffline
				msg = "computer went offline before closing session terminal"
			}
			if res.Detail() != "" {
				msg = msg + ": " + res.Detail()
			}
			finalRefusal := attemptEntry
			finalRefusal.Outcome = idleArchiveOutcomeRefused
			finalRefusal.RefusalCode = code
			finalRefusal.CloseOutcome = res.Outcome()
			finalPersisted := svc.finalizeIdleArchiveAudit(ctx, finalRefusal)
			if !finalPersisted {
				svc.enqueueIdleArchiveAuditRetry(finalRefusal)
			}
			writeIdleArchiveStatusJSON(w, status, assistantwire.IdleArchiveRefusalResponse{
				Message:        msg,
				Code:           code,
				AuditPersisted: finalPersisted,
				AuditID:        auditID,
				CloseOutcome:   res.Outcome(),
			})
			return
		}

		publishMark, err := svc.archives.CompleteClose(ctx, row, time.Now().UTC(), true)
		if err != nil {
			svc.host.Logf("idle archive %s/%s: note close: %v", row.MachineID, textfmt.Short(row.SessionID), err)
			svc.archives.RetryNativeArchiveClosed(ctx, row)
		}
		if publishMark != 0 {
			svc.host.PublishListAtArchiveMark(row.MachineID, publishMark)
		} else {
			svc.host.PublishList(row.MachineID)
		}

		closeRes := &assistantwire.IdleArchiveCloseResult{
			Closed:  res.Closed(),
			Outcome: res.Outcome(),
			Detail:  res.Detail(),
		}
		if res.ReasonKey() != "" {
			closeRes.Reason = i18n.T(i18n.OfWriter(w), res.ReasonKey())
		}
		outcome := idleclose.OutcomeArchivedNotRunning
		if res.Closed() {
			outcome = idleArchiveOutcomeArchivedAndClosed
		}
		finalEntry := attemptEntry
		finalEntry.Outcome = outcome
		finalEntry.CloseOutcome = res.Outcome()
		finalPersisted := svc.finalizeIdleArchiveAudit(ctx, finalEntry)
		if !finalPersisted {
			svc.enqueueIdleArchiveAuditRetry(finalEntry)
			writeIdleArchiveStatusJSON(w, http.StatusServiceUnavailable, assistantwire.IdleArchiveResponse{
				OK:                       false,
				Code:                     idleArchiveCodeAuditFinalizationPending,
				Message:                  "session was archived and terminal closed, but final audit outcome could not be persisted; durable retry queued",
				Archived:                 true,
				AlreadyArchived:          wasArchived,
				ObservedIdleSeconds:      obsSec,
				Close:                    closeRes,
				AuditID:                  auditID,
				AuditPersisted:           false,
				AuditFinalizationPending: true,
			})
			return
		}
		apierr.WriteJSON(w, assistantwire.IdleArchiveResponse{
			OK:                  true,
			Archived:            true,
			AlreadyArchived:     wasArchived,
			ObservedIdleSeconds: obsSec,
			Close:               closeRes,
			AuditID:             auditID,
			AuditPersisted:      true,
		})
		return
	}

	// Archive-only path (close_terminal: false): stage Persona's archive record under the per-session
	// lock without native-archive/publish side effects, re-verify protected state, and roll back if audit persistence fails.
	st, err := svc.archives.StageIdle(ctx, row, false)
	if err != nil {
		refuse(http.StatusInternalServerError, "archive_failed", err.Error(), &obsSec, "")
		return
	}
	reEv := svc.reverifyBeforeArchiveOnlyCommit(ctx, mid, sid, isExt, req.IdleMinutes, st)
	if reEv.storage != nil || reEv.notFound || reEv.refuse != "" {
		if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
			svc.host.Logf("idle archive %s/%s: rollback archive after reverify failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
		}
		svc.host.PublishList(row.MachineID)
		if reEv.storage != nil {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "storage_unavailable", reEv.storage)
		} else if reEv.notFound {
			apierr.Write(w, http.StatusNotFound, i18n.Err("hub-deleted_sessions.unknown"))
		} else {
			refuse(http.StatusConflict, reEv.refuse, reEv.refuseMsg, reEv.refuseObs, "")
		}
		return
	}
	row.ArchiveChangedAt = archiveread.ChangedAt(st.ChangedAt())
	obsSec = reEv.obsSec
	auditID, persisted := svc.recordIdleArchiveAudit(ctx, assistantwire.IdleArchiveAuditEntry{
		Actor:               actor,
		Extension:           extID,
		MachineID:           wireids.MachineID(mid),
		SessionID:           wireids.SessionID(row.SessionID),
		IdleMinutes:         req.IdleMinutes,
		ObservedIdleSeconds: &obsSec,
		CloseTerminal:       false,
		Outcome:             idleclose.OutcomeArchivedOnly,
		Reason:              req.Reason,
	})
	if !persisted {
		if rbErr := svc.archives.RollbackStage(ctx, st); rbErr != nil {
			svc.host.Logf("idle archive %s/%s: rollback archive after audit failure: %v", mid, textfmt.Short(row.SessionID), rbErr)
		}
		svc.host.PublishList(row.MachineID)
		apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", errors.New("could not persist idle archive audit entry"))
		return
	}
	if reEv.row.UpdatedAt.After(row.UpdatedAt) {
		row.UpdatedAt = reEv.row.UpdatedAt
	}
	svc.host.MarkRead(ctx, row)
	svc.archives.NativeWanted(st.Snapshot(), true)
	svc.host.PublishList(row.MachineID)
	apierr.WriteJSON(w, assistantwire.IdleArchiveResponse{
		OK:                  true,
		Archived:            true,
		ObservedIdleSeconds: obsSec,
		AuditID:             auditID,
		AuditPersisted:      persisted,
	})
}

func (svc *Owner) handleAgentIdleArchiveAudit(w http.ResponseWriter, r *http.Request) {
	_, extID, isExt, allowed := idleArchiveCaller(r)
	if !allowed {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-agent_archives.forbidden"))
		return
	}
	limit := idleArchiveAuditDefaultLim
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_limit", fmt.Errorf("limit %q must be a positive integer", raw))
			return
		}
		limit = min(n, idleArchiveAuditMaxLim)
	}
	filterMachine := strings.TrimSpace(r.URL.Query().Get("machine_id"))
	if filterMachine != "" {
		if m, ok := svc.host.Machine(filterMachine); ok {
			filterMachine = m
		}
	}
	filterSession := strings.TrimSpace(r.URL.Query().Get("session_id"))
	filterOutcome := strings.TrimSpace(r.URL.Query().Get("outcome"))

	entries, err := svc.loadIdleArchiveAudit(r.Context())
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, "audit_unavailable", err)
		return
	}
	out := make([]assistantwire.IdleArchiveAuditEntry, 0, min(len(entries), limit))
	for _, e := range entries {
		if isExt && e.Extension != extID {
			continue
		}
		if filterMachine != "" && string(e.MachineID) != filterMachine {
			continue
		}
		if filterSession != "" && string(e.SessionID) != filterSession {
			continue
		}
		if filterOutcome != "" && e.Outcome != filterOutcome {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	apierr.WriteJSON(w, assistantwire.IdleArchiveAuditResponse{Entries: out})
}
