// Package repomirrors coordinates repository mirror policy and synchronization
// between the Manager's Postgres store and the machines holding the caches.
//
//persona:layer application
package repomirrors

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
)

type repoMirrorStore interface {
	RepoMirror(ctx context.Context, machineID, repoID string) (*repositorywire.RepoMirrorRecord, error)
	ListRepoMirrors(ctx context.Context, machineID, repoID string) ([]repositorywire.RepoMirrorRecord, error)
	CreateOnDemandRepoMirror(ctx context.Context, machineID, repoID string, now time.Time) (*repositorywire.RepoMirrorRecord, error)
	ListDueAutoSyncRepoMirrors(ctx context.Context, now time.Time) ([]repositorywire.RepoMirrorRecord, error)
	UpsertRepoMirrorConfig(ctx context.Context, cfg repositorywire.RepoMirrorRecord) (repositorywire.RepoMirrorRecord, error)
	SaveRepoMirrorSyncResult(ctx context.Context, machineID, repoID string, res repositorywire.RepoMirrorSyncUpdate) error
	DeleteRepoMirror(ctx context.Context, machineID, repoID string) error
}

const (
	repoMirrorLoopIdleWait   = time.Minute
	repoMirrorCallTimeout    = repositorywire.MirrorEnsureTimeout
	repoMirrorMaxBackoff     = 6 * time.Hour
	repoMirrorErrorMaxRunes  = 300
	repoMirrorJitterFraction = 0.15
)

// Component manages the mirrors owned by this Manager.
type Component struct {
	host   Host
	wake   chan struct{}
	now    func() time.Time
	jitter func(time.Duration) time.Duration
}

func New(host Host) *Component {
	return &Component{host: host, wake: make(chan struct{}, 1)}
}

func (c *Component) Name() seam.ModuleName { return seam.NewModuleName("repo-mirrors") }

func (c *Component) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Component) clock() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func (c *Component) jitterDelta(base time.Duration) time.Duration {
	if c.jitter != nil {
		return c.jitter(base)
	}
	spread := int64(float64(base) * repoMirrorJitterFraction)
	if spread <= 0 {
		return 0
	}
	// Uniformly distributed in [-spread, +spread].
	return time.Duration(rand.Int64N(2*spread+1) - spread)
}

type repoMirrorProblem string

func (e repoMirrorProblem) Error() string { return string(e) }

func (c *Component) repoMirrorStore() (repoMirrorStore, error) {
	st, ok := c.host.Store().(repoMirrorStore)
	if !ok {
		return nil, repoMirrorProblem("store")
	}
	return st, nil
}

func (c *Component) writeError(w http.ResponseWriter, err error) {
	code, status := "store", http.StatusServiceUnavailable
	var prob repoMirrorProblem
	switch {
	case errors.As(err, &prob):
		code = string(prob)
		status = map[string]int{
			"invalid":          http.StatusBadRequest,
			"not_found":        http.StatusNotFound,
			"readonly":         http.StatusForbidden,
			"store":            http.StatusServiceUnavailable,
			"node_unavailable": http.StatusServiceUnavailable,
			"unsupported":      http.StatusConflict,
			"sync_failed":      http.StatusBadGateway,
			"remove_failed":    http.StatusBadGateway,
		}[code]
	default:
		c.host.WriteRepositoryError(w, err)
		return
	}
	if status == 0 {
		code, status = "store", http.StatusServiceUnavailable
	}
	apierr.WriteCode(w, status, "repo_mirror_"+code, i18n.Err("repo-mirrors."+code))
}

func (c *Component) readConfigBody(w http.ResponseWriter, r *http.Request, out any) bool {
	if !requestrole.Full(r) {
		c.writeError(w, repoMirrorProblem("readonly"))
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		c.writeError(w, repoMirrorProblem("invalid"))
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		c.writeError(w, repoMirrorProblem("invalid"))
		return false
	}
	return true
}

func sanitizeMirrorError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(err.Error()))
	runes := []rune(msg)
	if len(runes) > repoMirrorErrorMaxRunes {
		return string(runes[:repoMirrorErrorMaxRunes])
	}
	return msg
}

func isUnknownMirrorMethodError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unknown method repo.mirror.") || strings.Contains(msg, "unknown method")
}

// nextRepoMirrorSyncTime computes the next periodic sync time with exponential backoff on failures and jitter.
func nextRepoMirrorSyncTime(now time.Time, intervalMinutes, consecutiveFailures int, jitterFn func(time.Duration) time.Duration) time.Time {
	if intervalMinutes < repositorywire.MinMirrorSyncIntervalMinutes {
		intervalMinutes = repositorywire.DefaultMirrorSyncIntervalMinutes
	}
	if intervalMinutes > repositorywire.MaxMirrorSyncIntervalMinutes {
		intervalMinutes = repositorywire.MaxMirrorSyncIntervalMinutes
	}
	base := time.Duration(intervalMinutes) * time.Minute
	delay := base
	if consecutiveFailures > 0 {
		shift := min(consecutiveFailures-1, 4)
		delay = base << shift
		capDelay := max(repoMirrorMaxBackoff, base)
		if delay > capDelay {
			delay = capDelay
		}
	}
	if jitterFn != nil {
		delta := jitterFn(delay)
		if delay+delta >= time.Minute {
			delay += delta
		}
	}
	return now.UTC().Add(delay)
}

func (c *Component) defaultMirrorRecord(machineID, repoID string) repositorywire.RepoMirrorRecord {
	return repositorywire.RepoMirrorRecord{
		MachineID:           wireids.MachineID(machineID),
		RepoID:              repositorywire.RepositoryID(repoID),
		Enabled:             false,
		AutoSync:            false,
		SyncIntervalMinutes: repositorywire.DefaultMirrorSyncIntervalMinutes,
	}
}

func (c *Component) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("repo-mirror-sync"), c.repoMirrorSyncLoop)
	handle := func(pattern string, fn http.HandlerFunc) { k.Route(seam.NewRoute(pattern, fn)) }
	handle("GET /api/v1/assistant/repositories/mirrors", func(w http.ResponseWriter, r *http.Request) {
		st, err := c.repoMirrorStore()
		if err != nil {
			c.writeError(w, err)
			return
		}
		machineID := strings.TrimSpace(r.URL.Query().Get("machine_id"))
		repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
		if machineID != "" && !repositorywire.ValidateMirrorMachineID(machineID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		if repoID != "" && !repositorywire.ValidateMirrorRepoID(repoID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		records, err := st.ListRepoMirrors(r.Context(), machineID, repoID)
		if err != nil {
			c.writeError(w, repoMirrorProblem("store"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": c.host.ManagerIdentity(), "mirrors": records})
	})

	handle("GET /api/v1/assistant/repositories/{id}/mirrors/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		repoID := r.PathValue("id")
		machineID := r.PathValue("machine_id")
		if !repositorywire.ValidateMirrorRepoID(repoID) || !repositorywire.ValidateMirrorMachineID(machineID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		st, err := c.repoMirrorStore()
		if err != nil {
			c.writeError(w, err)
			return
		}
		rec, err := st.RepoMirror(r.Context(), machineID, repoID)
		if err != nil {
			c.writeError(w, repoMirrorProblem("store"))
			return
		}
		out := c.defaultMirrorRecord(machineID, repoID)
		if rec != nil {
			out = *rec
		}
		resp := map[string]any{"manager": c.host.ManagerIdentity(), "mirror": out}
		if r.URL.Query().Get("live") == "1" {
			if _, ok := c.host.Device(r.Context(), machineID); ok {
				var live repositorywire.MirrorStatusResponse
				callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
				err := c.host.Call(callCtx, machineID, repositorywire.MethodRepoMirrorStatus, repositorywire.MirrorStatusRequest{RepoID: repositorywire.RepositoryID(repoID)}, &live)
				cancel()
				if err == nil && live.Mirror != nil {
					resp["live"] = live.Mirror
				}
			}
		}
		apierr.WriteJSON(w, resp)
	})

	handle("PUT /api/v1/assistant/repositories/{id}/mirrors/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		repoID := r.PathValue("id")
		machineID := r.PathValue("machine_id")
		if !repositorywire.ValidateMirrorRepoID(repoID) || !repositorywire.ValidateMirrorMachineID(machineID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		var in repositorywire.RepoMirrorConfigInput
		if !c.readConfigBody(w, r, &in) {
			return
		}
		if in.AutoSync && !in.Enabled {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		interval, err := repositorywire.NormalizeMirrorSyncIntervalMinutes(in.SyncIntervalMinutes)
		if err != nil {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		if _, _, err := c.host.MirrorSource(r.Context(), repoID); err != nil {
			c.writeError(w, err)
			return
		}
		st, err := c.repoMirrorStore()
		if err != nil {
			c.writeError(w, err)
			return
		}
		now := c.clock()
		existing, err := st.RepoMirror(r.Context(), machineID, repoID)
		if err != nil {
			c.writeError(w, repoMirrorProblem("store"))
			return
		}
		var nextSyncAt time.Time
		if in.Enabled && in.AutoSync {
			if existing != nil && !existing.LastSyncedAt.IsZero() {
				nextSyncAt = nextRepoMirrorSyncTime(now, interval, 0, c.jitterDelta)
			} else {
				// Never synced yet: eligible on the next pass immediately.
				nextSyncAt = now
			}
		}
		saved, err := st.UpsertRepoMirrorConfig(r.Context(), repositorywire.RepoMirrorRecord{
			MachineID:           wireids.MachineID(machineID),
			RepoID:              repositorywire.RepositoryID(repoID),
			Enabled:             in.Enabled,
			AutoSync:            in.AutoSync,
			SyncIntervalMinutes: interval,
			NextSyncAt:          nextSyncAt,
			UpdatedAt:           now,
		})
		if err != nil {
			c.writeError(w, repoMirrorProblem("store"))
			return
		}
		if saved.Enabled && saved.AutoSync {
			c.signal()
		}
		apierr.WriteJSON(w, map[string]any{"manager": c.host.ManagerIdentity(), "mirror": saved})
	})

	handle(assistantwire.RouteRepoMirrorSync, func(w http.ResponseWriter, r *http.Request) {
		repoID := r.PathValue("id")
		machineID := r.PathValue("machine_id")
		if !repositorywire.ValidateMirrorRepoID(repoID) || !repositorywire.ValidateMirrorMachineID(machineID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		var in struct {
			Force      bool `json:"force,omitempty"`
			TTLSeconds int  `json:"ttl_seconds,omitempty"`
		}
		if !requestrole.Full(r) {
			c.writeError(w, repoMirrorProblem("readonly"))
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
			d := json.NewDecoder(r.Body)
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil {
				if !errors.Is(err, io.EOF) {
					c.writeError(w, repoMirrorProblem("invalid"))
					return
				}
			} else if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
				c.writeError(w, repoMirrorProblem("invalid"))
				return
			}
		}
		if _, err := repositorywire.NormalizeMirrorTTLSeconds(in.TTLSeconds); err != nil {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		rec, live, err := c.ensure(r.Context(), machineID, repoID, in.TTLSeconds, in.Force)
		if err != nil {
			c.writeError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": c.host.ManagerIdentity(), "mirror": rec, "live": live})
	})

	handle("DELETE /api/v1/assistant/repositories/{id}/mirrors/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			c.writeError(w, repoMirrorProblem("readonly"))
			return
		}
		repoID := r.PathValue("id")
		machineID := r.PathValue("machine_id")
		if !repositorywire.ValidateMirrorRepoID(repoID) || !repositorywire.ValidateMirrorMachineID(machineID) {
			c.writeError(w, repoMirrorProblem("invalid"))
			return
		}
		force := r.URL.Query().Get("force") == "1"
		res, err := c.remove(r.Context(), machineID, repoID, force)
		if err != nil {
			c.writeError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": c.host.ManagerIdentity(), "removed": res.Removed, "freed_bytes": res.FreedBytes})
	})
}

// ensure triggers repo.mirror.ensure on machineID for an enabled mirror and persists sync status.
func (c *Component) ensure(ctx context.Context, machineID, repoID string, ttlSeconds int, force bool) (repositorywire.RepoMirrorRecord, repositorywire.MirrorInfo, error) {
	st, err := c.repoMirrorStore()
	if err != nil {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, err
	}
	rec, err := st.RepoMirror(ctx, machineID, repoID)
	if err != nil {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, repoMirrorProblem("store")
	}
	if rec == nil || !rec.Enabled {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, repoMirrorProblem("not_found")
	}
	identity, cloneURL, err := c.host.MirrorSource(ctx, repoID)
	if err != nil {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, err
	}
	if _, ok := c.host.Device(ctx, machineID); !ok {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, repoMirrorProblem("node_unavailable")
	}
	info, err := c.callAndRecordRepoMirrorEnsure(ctx, st, *rec, identity, cloneURL, ttlSeconds, force, false)
	if err != nil {
		return repositorywire.RepoMirrorRecord{}, repositorywire.MirrorInfo{}, err
	}
	updated, readErr := st.RepoMirror(ctx, machineID, repoID)
	if readErr != nil || updated == nil {
		return *rec, info, nil
	}
	return *updated, info, nil
}

// remove deletes the managed bare mirror on machineID and removes its Manager configuration row.
func (c *Component) remove(ctx context.Context, machineID, repoID string, forceLocalOnly bool) (repositorywire.MirrorRemoveResponse, error) {
	st, err := c.repoMirrorStore()
	if err != nil {
		return repositorywire.MirrorRemoveResponse{}, err
	}
	var res repositorywire.MirrorRemoveResponse
	if _, ok := c.host.Device(ctx, machineID); ok {
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = c.host.Call(callCtx, machineID, repositorywire.MethodRepoMirrorRemove, repositorywire.MirrorRemoveRequest{RepoID: repositorywire.RepositoryID(repoID)}, &res)
		cancel()
		if err != nil && !isUnknownMirrorMethodError(err) {
			if !forceLocalOnly {
				return repositorywire.MirrorRemoveResponse{}, repoMirrorProblem("remove_failed")
			}
		}
	} else if !forceLocalOnly {
		return repositorywire.MirrorRemoveResponse{}, repoMirrorProblem("node_unavailable")
	}
	if err := st.DeleteRepoMirror(ctx, machineID, repoID); err != nil {
		return repositorywire.MirrorRemoveResponse{}, repoMirrorProblem("store")
	}
	return res, nil
}

func repoMirrorTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (c *Component) callAndRecordRepoMirrorEnsure(ctx context.Context, st repoMirrorStore, rec repositorywire.RepoMirrorRecord, identity repositorywire.Identity, cloneURL string, ttlSeconds int, force, periodic bool) (repositorywire.MirrorInfo, error) {
	if ttlSeconds == 0 {
		ttlSeconds = repositorywire.DefaultMirrorFetchTTLSeconds
	}
	machineID, repoID := rec.MachineID.String(), string(rec.RepoID)
	var info repositorywire.MirrorInfo
	callCtx, cancel := context.WithTimeout(ctx, repoMirrorCallTimeout)
	err := c.host.Call(callCtx, machineID, repositorywire.MethodRepoMirrorEnsure, repositorywire.MirrorEnsureRequest{
		RepoID:     rec.RepoID,
		Identity:   identity,
		CloneURL:   cloneURL,
		TTLSeconds: ttlSeconds,
		Force:      force,
	}, &info)
	cancel()
	now := c.clock()
	if err != nil {
		if isUnknownMirrorMethodError(err) {
			return repositorywire.MirrorInfo{}, repoMirrorProblem("unsupported")
		}
		failures := rec.ConsecutiveFailures
		nextSync := repoMirrorTimePtr(rec.NextSyncAt)
		if periodic {
			failures++
			if rec.Enabled && rec.AutoSync {
				t := nextRepoMirrorSyncTime(now, rec.SyncIntervalMinutes, failures, c.jitterDelta)
				nextSync = &t
			}
		}
		_ = st.SaveRepoMirrorSyncResult(ctx, machineID, repoID, repositorywire.RepoMirrorSyncUpdate{
			LastError:           sanitizeMirrorError(err),
			ConsecutiveFailures: failures,
			NextSyncAt:          nextSync,
			UpdatedAt:           now,
		})
		return repositorywire.MirrorInfo{}, repoMirrorProblem("sync_failed")
	}
	// A non-periodic TTL-fresh hit did not fetch; avoid unnecessary writes and never push next_sync_at forward.
	if !periodic && !info.Fetched && info.SkippedReason == "ttl_fresh" && !rec.LastSyncedAt.IsZero() {
		return info, nil
	}
	syncedAt := now
	if !info.LastSyncedAt.IsZero() {
		syncedAt = info.LastSyncedAt.UTC()
	}
	nextSync := repoMirrorTimePtr(rec.NextSyncAt)
	if periodic && rec.Enabled && rec.AutoSync {
		t := nextRepoMirrorSyncTime(now, rec.SyncIntervalMinutes, 0, c.jitterDelta)
		nextSync = &t
	}
	_ = st.SaveRepoMirrorSyncResult(ctx, machineID, repoID, repositorywire.RepoMirrorSyncUpdate{
		LastSyncedAt:        &syncedAt,
		LastHeadCommit:      info.HeadCommit,
		LastDefaultRef:      info.DefaultRef,
		LastError:           "",
		DiskBytes:           info.DiskBytes,
		HasDiskBytes:        info.DiskBytes > 0,
		ConsecutiveFailures: 0,
		NextSyncAt:          nextSync,
		UpdatedAt:           now,
	})
	return info, nil
}

// PrepareEnabledMirrors enrolls registered remote repositories on demand, honors saved
// settings, and returns the IDs of mirrors ready within TTL. Workspaces can prepare directly when
// a mirror is unavailable or the Node does not support the mirror RPC.
func (c *Component) PrepareEnabledMirrors(ctx context.Context, r *taskworkspace.Record) []string {
	if ctx.Err() != nil || r == nil || len(r.Plan.Source.Repositories.Repositories) == 0 {
		return nil
	}
	st, err := c.repoMirrorStore()
	if err != nil {
		return nil
	}
	machineID := r.Plan.Source.MachineID
	var ready []string
	for _, prep := range r.Plan.Source.Repositories.Repositories {
		if ctx.Err() != nil {
			break
		}
		if prep.Local != nil || !repositorywire.ValidateMirrorRepoID(prep.RepoID) {
			continue
		}
		rec, err := st.RepoMirror(ctx, machineID, prep.RepoID)
		// Link-only repositories have no catalog revision in the saved source snapshot.
		if err == nil && rec == nil && prep.SourceSnapshot.CatalogRevision > 0 && ctx.Err() == nil {
			rec, err = st.CreateOnDemandRepoMirror(ctx, machineID, prep.RepoID, c.clock())
		}
		if err != nil || rec == nil || !rec.Enabled || ctx.Err() != nil {
			continue
		}
		info, ensureErr := c.callAndRecordRepoMirrorEnsure(
			ctx, st, *rec,
			prep.SourceSnapshot.Identity,
			prep.SourceSnapshot.CloneURL,
			repositorywire.DefaultMirrorFetchTTLSeconds,
			false,
			false,
		)
		if ensureErr != nil {
			if errors.Is(ensureErr, repoMirrorProblem("unsupported")) {
				return nil
			}
			continue
		}
		if info.Exists {
			ready = append(ready, string(rec.RepoID))
		}
	}
	return ready
}

// repoMirrorSyncLoop runs optional, opt-in low-frequency periodic mirror syncs.
// When no mirrors have enabled=true && auto_sync=true, it performs zero Node RPCs.
func (c *Component) repoMirrorSyncLoop(ctx context.Context) {
	for {
		wait := repoMirrorLoopIdleWait
		if !c.host.Hello(ctx).Assistant.Standby {
			if next := c.runRepoMirrorSyncPass(ctx); !next.IsZero() {
				if delta := next.Sub(c.clock()); delta < wait {
					wait = max(delta, time.Second)
				}
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-c.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// runRepoMirrorSyncPass executes one sweep of due auto-sync mirrors and returns the earliest
// next scheduled sync time (zero if none are due or no auto-sync mirrors exist).
func (c *Component) runRepoMirrorSyncPass(ctx context.Context) time.Time {
	st, err := c.repoMirrorStore()
	if err != nil {
		return time.Time{}
	}
	now := c.clock()
	due, err := st.ListDueAutoSyncRepoMirrors(ctx, now)
	if err != nil || len(due) == 0 {
		return time.Time{}
	}
	var earliest time.Time
	for _, rec := range due {
		if ctx.Err() != nil {
			break
		}
		machineID, repoID := rec.MachineID.String(), string(rec.RepoID)
		if _, online := c.host.Device(ctx, machineID); !online {
			next := nextRepoMirrorSyncTime(now, rec.SyncIntervalMinutes, rec.ConsecutiveFailures+1, c.jitterDelta)
			_ = st.SaveRepoMirrorSyncResult(ctx, machineID, repoID, repositorywire.RepoMirrorSyncUpdate{
				LastError:           "node_unavailable",
				ConsecutiveFailures: rec.ConsecutiveFailures + 1,
				NextSyncAt:          &next,
				UpdatedAt:           now,
			})
			if earliest.IsZero() || next.Before(earliest) {
				earliest = next
			}
			continue
		}
		identity, cloneURL, err := c.host.MirrorSource(ctx, repoID)
		if err != nil {
			next := nextRepoMirrorSyncTime(now, rec.SyncIntervalMinutes, rec.ConsecutiveFailures+1, c.jitterDelta)
			_ = st.SaveRepoMirrorSyncResult(ctx, machineID, repoID, repositorywire.RepoMirrorSyncUpdate{
				LastError:           sanitizeMirrorError(err),
				ConsecutiveFailures: rec.ConsecutiveFailures + 1,
				NextSyncAt:          &next,
				UpdatedAt:           now,
			})
			if earliest.IsZero() || next.Before(earliest) {
				earliest = next
			}
			continue
		}
		_, ensureErr := c.callAndRecordRepoMirrorEnsure(ctx, st, rec, identity, cloneURL, repositorywire.DefaultMirrorFetchTTLSeconds, false, true)
		if errors.Is(ensureErr, repoMirrorProblem("unsupported")) {
			next := nextRepoMirrorSyncTime(now, rec.SyncIntervalMinutes, rec.ConsecutiveFailures+1, c.jitterDelta)
			_ = st.SaveRepoMirrorSyncResult(ctx, machineID, repoID, repositorywire.RepoMirrorSyncUpdate{
				LastError:           "unsupported",
				ConsecutiveFailures: rec.ConsecutiveFailures + 1,
				NextSyncAt:          &next,
				UpdatedAt:           now,
			})
		}
		if updated, err := st.RepoMirror(ctx, machineID, repoID); err == nil && updated != nil && !updated.NextSyncAt.IsZero() {
			if earliest.IsZero() || updated.NextSyncAt.Before(earliest) {
				earliest = updated.NextSyncAt
			}
		}
	}
	return earliest
}
