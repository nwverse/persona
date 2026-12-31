package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The override belongs to one manager. Only archive maintenance and its scan
// lane consult it. Neither the engine nor the scheduler waits for a resume.
type archiveControl struct {
	resume         chan struct{}
	until          atomic.Pointer[time.Time]
	mu             sync.Mutex
	timer          *time.Timer
	action, reason string
	scans          map[context.Context]context.CancelFunc
	stopped        bool
}

func (a *archiveControl) paused() bool {
	until := a.until.Load()
	return until != nil && time.Now().Before(*until)
}

// Register only scans that already honor cancellation between records. Never
// propagate a pause to ingestion, chat compression writes or live sweeps.
func (a *archiveControl) scan(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.stopped || a.paused() {
		cancel()
	} else {
		if a.scans == nil {
			a.scans = make(map[context.Context]context.CancelFunc)
		}
		a.scans[ctx] = cancel
	}
	a.mu.Unlock()
	return ctx, func() {
		cancel()
		a.mu.Lock()
		delete(a.scans, ctx)
		a.mu.Unlock()
	}
}

func (a *archiveControl) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	if a.timer != nil {
		a.timer.Stop()
	}
	for _, cancel := range a.scans {
		cancel()
	}
}

type archiveCommand struct {
	action, reason string
	seconds        int
}

type archiveStatus struct {
	Paused      bool   `json:"paused"`
	Environment string `json:"environment_mode"`
	Remaining   int    `json:"remaining_seconds"`
	Expires     string `json:"expires_at,omitempty"`
	Action      string `json:"last_action,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// A timer, a status read and a replacement command all check the current
// monotonic deadline under the same lock. A late callback cannot undo a renewal.
func (c *Component) archiveMaintenance(cmd archiveCommand, actor string) (archiveStatus, bool) {
	a := &c.archiveControl
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return archiveStatus{}, false
	}
	now := time.Now()
	until := a.until.Load()
	hadPause := until != nil
	expired := hadPause && !now.Before(*until)
	previousReason := a.reason
	if expired || cmd.action != "" {
		if a.timer != nil {
			a.timer.Stop()
			a.timer = nil
		}
		if cmd.action == "" {
			a.action = "expire"
		} else {
			a.action, a.reason = cmd.action, cmd.reason
		}
		until = nil
		if cmd.action == "pause" {
			end := now.Add(time.Duration(cmd.seconds) * time.Second)
			until = &end
			a.timer = time.AfterFunc(time.Until(end), func() { c.archiveMaintenance(archiveCommand{}, "timer") })
		}
		a.until.Store(until)
		if until != nil {
			for _, cancel := range a.scans {
				cancel()
			}
		}
	}
	status := archiveStatus{Action: a.action, Reason: a.reason}
	a.mu.Unlock()

	policy, _ := parseKBArchiveMaintenance(os.Getenv(kbArchiveMaintenanceEnv))
	status.Environment = policy.mode
	status.Paused = until != nil || policy.paused
	if until != nil {
		status.Remaining = int((until.Sub(now) + time.Second - 1) / time.Second)
		status.Expires = until.UTC().Format(time.RFC3339Nano)
	}
	if hadPause && !status.Paused {
		select {
		case a.resume <- struct{}{}:
		default:
		}
	}
	// Log outside the lock. The transition timestamp orders events even
	// when two callers reach the logger in the opposite order.
	if expired {
		c.host.Logf("kb: event=archive_maintenance action=expire actor=timer reason=%q environment=%s at=%s",
			previousReason, policy.mode, now.UTC().Format(time.RFC3339Nano))
	}
	if cmd.action != "" {
		c.host.Logf("kb: event=archive_maintenance action=%s actor=%s ttl_seconds=%d reason=%q environment=%s expires_at=%q at=%s",
			cmd.action, actor, cmd.seconds, cmd.reason, policy.mode, status.Expires, now.UTC().Format(time.RFC3339Nano))
	}
	return status, true
}

// Reasons are short operational labels. Keep free-form payloads out of logs.
var archiveReason = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _-]{0,95}$`)

func (cmd *archiveCommand) decode(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := d.Token(); start != json.Delim('{') {
		return false
	}
	fields := map[string]any{"action": &cmd.action, "reason": &cmd.reason, "ttl_seconds": &cmd.seconds}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || d.Decode(fields[name]) != nil {
			return false
		}
		delete(fields, name) // reject a second occurrence, including escaped spellings
	}
	cmd.reason = strings.TrimSpace(cmd.reason)
	if !archiveReason.MatchString(cmd.reason) {
		return false
	}
	switch cmd.action {
	case "pause":
		return cmd.seconds >= 1 && cmd.seconds <= 3600
	case "resume":
		return fields["ttl_seconds"] != nil // TTL must be absent, even a null is invalid
	default:
		return false
	}
}

func (c *Component) archiveMaintenanceRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	role, _, valid := assistantwire.SingleRoleHeader(r)
	if !valid || role != "full" || !assistantwire.DeviceRequest(r) || !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var cmd archiveCommand
	if r.Method == http.MethodPost {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if err != nil {
			c.bodyError(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		if !cmd.decode(raw) {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_archive_maintenance", i18n.Err("http-status.bad_request"))
			return
		}
	}
	actor := "hub"
	if r.Header.Get(assistantwire.DeviceIDHeader) != "" {
		actor = "device"
	}
	status, ok := c.archiveMaintenance(cmd, actor)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errKBRouteNotOpen)
		return
	}
	apierr.WriteJSON(w, status)
}
