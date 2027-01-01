package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
)

// FrontWait is what the hub's front process (hubedge, which holds the port) waits for before the hub replaces it after
// an update: the computers whose sessions that cuts, those without a resident node, to confirm that they are idle
// (VerifyRefreshIdle). That wait has no limit, so it says in the log what holds it, and `personad hub doctor` asks the
// running hub for it (#42083). A nil one notes nothing.
type FrontWait struct {
	name func(machine string) string
	logf func(string, ...any)

	mu      sync.Mutex
	until   time.Time // the ordinary update in Handover, zero for an Edge refresh
	refusal error     // the last answer of a check (Watch)
	since   time.Time // when the wait was first refused; zero: nothing waits
	what    frontRefusal
	machine string                     // what's computer by name
	said    map[frontRefusal]time.Time // when each refusal was last logged
}

// frontRefusal is what refused: a computer ("" is none in particular) and the reason's code, or the edge's own words.
type frontRefusal struct{ machine, reason string }

// frontWaitSay is how long a refusal that was logged is not logged again, whatever came between.
const frontWaitSay = time.Hour

// NewFrontWait names computers with name and writes with logf.
func NewFrontWait(name func(machine string) string, logf func(string, ...any)) *FrontWait {
	return &FrontWait{name: name, logf: logf}
}

// Watch is check, with its answer remembered: the edge returns a refusal as text only.
func (w *FrontWait) Watch(check func() error) func() error {
	return func() error {
		err := check()
		w.mu.Lock()
		w.refusal = err
		w.mu.Unlock()
		return err
	}
}

// idleSlot is the hub's side of the edge (*hubedge.Slot), as far as it takes the idle checks.
type idleSlot interface {
	SetIdle(check func() error)
	SetReleaseCheck(check func() error)
	SetRefreshCheck(check func(reserve bool) error)
}

// WatchSlot gives slot its idle checks, watched: the update switch's shared check
// for idle and release, and the front-process replacement's refresh check.
func (w *FrontWait) WatchSlot(slot idleSlot, check func(reserve bool) error, refresh func(reserve bool) error) {
	slot.SetIdle(w.Watch(func() error { return check(false) }))
	slot.SetReleaseCheck(w.Watch(func() error { return check(true) }))
	slot.SetRefreshCheck(func(reserve bool) error { return w.Watch(func() error { return refresh(reserve) })() })
}

// Deadline is the activity deadline for the switch that is asking the slot.
func (w *FrontWait) Deadline() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.until
}

// Handover runs an update's switch, which asks the slot's checks. refusal is the check's own answer, which names the
// computer, when the switch was refused for that; the edge passes it on as text only.
func (w *FrontWait) Handover(until time.Time, switchTo func() error) (refusal, err error) {
	if w == nil {
		return nil, switchTo()
	}
	w.mu.Lock()
	w.refusal, w.until = nil, until
	w.mu.Unlock()
	err = switchTo()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.until = time.Time{}
	if _, _, ok := IdleRefusalParts(w.refusal); err != nil && ok {
		refusal = w.refusal
	}
	return refusal, err
}

// trying forgets what a check answered somebody else, such as an update that asked before.
func (w *FrontWait) trying() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.refusal = nil
	w.mu.Unlock()
}

// frontNotReady is the reason's code for hubedge.ErrNotReady: no computer is in the way.
const frontNotReady = "upgrade_check_failed"

// refused notes that a try to replace the front process was refused with err.
func (w *FrontWait) refused(err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	refusal := w.refusal
	w.refusal = nil
	w.mu.Unlock()
	machine, reason, ok := IdleRefusalParts(refusal)
	switch {
	case errors.Is(err, hubedge.ErrNotReady):
		machine, reason = "", frontNotReady
	case !ok: // the edge's own reason, such as no answer in time
		reason = strings.TrimPrefix(err.Error(), hubedge.ErrBusy.Error()+": ")
	}
	name := ""
	if machine != "" {
		name = w.name(machine) // under no lock: the view is read under the updater's
	}

	w.mu.Lock()
	now := time.Now()
	if w.since.IsZero() {
		w.since, w.said = now, map[frontRefusal]time.Time{}
	}
	w.what, w.machine = frontRefusal{machine, reason}, name
	for k, at := range w.said {
		if now.Sub(at) >= frontWaitSay {
			delete(w.said, k)
		}
	}
	_, quiet := w.said[w.what]
	if !quiet {
		w.said[w.what] = now
	}
	since := w.since
	w.mu.Unlock()
	if quiet {
		return
	}
	why := "the idle check says: " + reason
	switch {
	case reason == frontNotReady:
		why = "the installed program does not pass its upgrade check (personad upgrade check)"
	case name != "":
		why = "replacing it could interrupt sessions on computer " + name + ", which does not confirm that it is idle: " + reason
	}
	w.logf("update: the hub's front process still runs the previous program, waiting since %s: %s", since.Format(time.RFC3339), why)
}

// over ends the wait: with err nil the front process was replaced, or this hub stops trying (it is held, serves another
// slot, or does not say what it runs). The updater logs an err.
func (w *FrontWait) over(err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	since := w.since
	w.since, w.what, w.machine, w.said, w.refusal = time.Time{}, frontRefusal{}, "", nil, nil
	w.mu.Unlock()
	if !since.IsZero() && err == nil {
		w.logf("update: the hub's front process is no longer waited for, after %s", time.Since(since).Round(time.Second))
	}
}

// FrontWaitView is the wait in GET /api/v1/hub/update, for `personad hub doctor`.
type FrontWaitView = frontWaitView

type frontWaitView struct {
	Since     time.Time `json:"since"`
	MachineID string    `json:"machine_id,omitempty"`
	Machine   string    `json:"machine,omitempty"`
	Reason    string    `json:"reason"` // a refusal's code (IdleRefusalParts, frontNotReady), or the edge's own words
}

// View is the wait now; nil when nothing waits.
func (w *FrontWait) View() *FrontWaitView {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.since.IsZero() {
		return nil
	}
	return &FrontWaitView{Since: w.since, MachineID: w.what.machine, Machine: w.machine, Reason: w.what.reason}
}

// ReportDoctorFrontWait asks the running hub through get whether its front process waits, for how long and for what. A hub that
// does not say (an older one) leaves the doctor as it was.
func ReportDoctorFrontWait(ctx context.Context, get func(context.Context, string) (*http.Response, error), l i18n.Lang, info func(item, detail string)) {
	resp, err := get(ctx, "/api/v1/hub/update")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var body struct {
		Wait *FrontWaitView `json:"front_process_wait"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body) != nil || body.Wait == nil {
		return
	}
	who := body.Wait.Machine
	if who == "" {
		who = body.Wait.MachineID
	}
	key, args := "hub-doctor.front_wait", i18n.Args{"waited": waitedText(l, time.Since(body.Wait.Since)), "reason": frontWaitReason(l, body.Wait.Reason)}
	switch {
	case body.Wait.Reason == frontNotReady:
		key = "hub-doctor.front_wait_check"
	case who != "":
		key, args["computer"] = "hub-doctor.front_wait_computer", i18n.Verbatim(who)
	}
	info(i18n.T(l, "hub-doctor.item_front"), i18n.T(l, key, args))
}

// waitedText says how long, not since when: the hub's clock has the hub's time zone, not the reader's.
func waitedText(l i18n.Lang, d time.Duration) string {
	s := int64(max(d, 0) / time.Second)
	switch {
	case s < 60:
		return i18n.T(l, "link-cli.duration_seconds", i18n.Args{"count": s})
	case s < 3600:
		return i18n.T(l, "link-cli.duration_minutes", i18n.Args{"count": s / 60})
	case s < 24*3600:
		return i18n.T(l, "link-cli.duration_hours_minutes", i18n.Args{"hours": s / 3600, "minutes": s % 3600 / 60})
	}
	return i18n.T(l, "link-cli.duration_days_hours", i18n.Args{"days": s / (24 * 3600), "hours": s % (24 * 3600) / 3600})
}

func frontWaitReason(l i18n.Lang, reason string) string {
	switch reason {
	case BusyConversationTurn, BusyConversationNeedsYou, "session_busy_or_unknown":
		return updateText(l, "broadcast_busy")
	case BusyMachineRedeploying:
		return updateText(l, "busy_redeploying")
	case "native_idle_unsupported": // the update page's text says "this computer", which in a terminal is the hub's
		return i18n.T(l, "hub-doctor.front_reason_old")
	}
	return updateText(l, idleRefusalTextKey(reason))
}
