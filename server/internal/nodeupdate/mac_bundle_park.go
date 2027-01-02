package nodeupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	defaultBundleHandoffGrace = 15 * time.Second
	defaultBundleParkTTL      = 20 * time.Second
	maxBundleParkTTL          = 60 * time.Second
)

// ResidentGate is the resident node's admission and its announcements, which a bundle swap holds still.
type ResidentGate interface {
	Preparing() bool
	SetGrace(grace time.Duration)
	// Prepare drains admitted work and pauses admission; Resume opens it again.
	Prepare(ctx context.Context) error
	Resume()
	Announce(ctx context.Context) error
	CancelAnnouncement()
	// Freeze pauses admission for the exit. With onlyIdle it refuses, and answers false, while the node has work.
	Freeze(onlyIdle bool) bool
}

// BundlePark is a resident node parked while an external updater swaps the .app bundle it runs from. A park ends with
// the exit, a cancel, or its own time limit.
type BundlePark struct {
	exit      func()
	preparing sync.Mutex // one prepare at a time

	mu     sync.Mutex // the fields below; held over the gate's Freeze and Resume, which never call back
	parked bool
	token  string
	gen    uint64
	timer  *time.Timer
}

// NewBundlePark is a node that is not parked. exit is the shutdown bundle_update.commit_exit runs to exit cleanly, so
// that launchd respawns the newly swapped bundle executable without waiting for a timeout or SIGKILL.
func NewBundlePark(exit func()) *BundlePark { return &BundlePark{exit: exit} }

// BundleUpdate runs the bundle_update.* calls on one resident node's park. The zero BundleUpdate is a node without a
// resident reload: it refuses them all.
type BundleUpdate struct {
	park *BundlePark
	gate ResidentGate
	mark func() error
}

// NewBundleUpdate binds park to the node's gate and to mark, which writes the node-restarting mark.
func NewBundleUpdate(park *BundlePark, gate ResidentGate, mark func() error) BundleUpdate {
	return BundleUpdate{park: park, gate: gate, mark: mark}
}

func randomBundleParkToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// hold parks under token for at most ttl. The caller holds p.mu.
func (u BundleUpdate) hold(token string, ttl time.Duration) {
	p := u.park
	if p.timer != nil {
		p.timer.Stop()
	}
	p.parked, p.token = true, token
	p.gen++
	gen := p.gen
	p.timer = time.AfterFunc(ttl, func() { u.expire(gen) })
}

// release ends the park. The caller holds p.mu.
func (p *BundlePark) release() {
	p.parked, p.token = false, ""
	p.gen++
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

// prepare drains idle headless work, writes node-restarting, announces node.restarting to connected managers, and
// parks admission until commit_exit arrives, cancel is called, or parkTTL expires. A parked node keeps its token.
func (u BundleUpdate) prepare(ctx context.Context, grace, parkTTL time.Duration) (string, error) {
	if grace == 0 {
		grace = defaultBundleHandoffGrace
	}
	if parkTTL == 0 {
		parkTTL = defaultBundleParkTTL
	}
	p := u.park
	p.preparing.Lock()
	defer p.preparing.Unlock()

	p.mu.Lock()
	if p.parked {
		defer p.mu.Unlock()
		u.hold(p.token, parkTTL)
		return p.token, nil
	}
	p.mu.Unlock()
	if u.gate.Preparing() {
		return "", errors.New("resident reload is already preparing")
	}

	u.gate.SetGrace(grace)
	if err := u.gate.Prepare(ctx); err != nil {
		return "", err
	}
	_ = u.mark()

	annCtx, cancelAnn := context.WithTimeout(ctx, 2*time.Second)
	err := u.gate.Announce(annCtx)
	cancelAnn()
	var token string
	if err == nil {
		token, err = randomBundleParkToken()
	}
	if err != nil {
		u.gate.CancelAnnouncement()
		u.gate.Resume()
		return "", err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	u.hold(token, parkTTL)
	return token, nil
}

// expire ends the park gen started, when it is still that one.
func (u BundleUpdate) expire(gen uint64) {
	p := u.park
	p.mu.Lock()
	if !p.parked || p.gen != gen {
		p.mu.Unlock()
		return
	}
	p.release()
	u.gate.Resume()
	p.mu.Unlock()
	u.gate.CancelAnnouncement()
}

// cancel aborts an active park, clears the restart barriers and resumes admission. An empty token cancels any park.
func (u BundleUpdate) cancel(token string) bool {
	p := u.park
	p.mu.Lock()
	if !p.parked || (token != "" && token != p.token) {
		p.mu.Unlock()
		return false
	}
	p.release()
	u.gate.Resume()
	p.mu.Unlock()
	u.gate.CancelAnnouncement()
	return true
}

// commitExit checks the park, or that an unparked node is idle, refreshes node-restarting, and returns the graceful
// shutdown to run once the caller has written its acknowledgement.
func (u BundleUpdate) commitExit(token string) (func(), error) {
	p := u.park
	p.mu.Lock()
	if p.parked && token != "" && token != p.token {
		p.mu.Unlock()
		return nil, errors.New("bundle update park token mismatch")
	}
	if !u.gate.Freeze(!p.parked) {
		p.mu.Unlock()
		return nil, errors.New("node is busy; call bundle_update.prepare first")
	}
	if p.parked {
		p.release()
	}
	p.mu.Unlock()

	_ = u.mark()
	return p.exit, nil
}

// HandleSock answers one bundle_update.* request of the node's local socket. handled is false for any other kind.
// postWrite, when set, runs once the answer has been written whole.
func (u BundleUpdate) HandleSock(ctx context.Context, kind string, input json.RawMessage) (resp any, postWrite func(), handled bool) {
	switch kind {
	case "bundle_update.prepare", "bundle_update.cancel", "bundle_update.commit_exit":
	default:
		return nil, nil, false
	}
	refuse := func(reason string) (any, func(), bool) {
		return map[string]any{"ok": false, "error": reason}, nil, true
	}
	if u.park == nil {
		return refuse("resident reload unavailable")
	}
	var wait struct {
		HandoffGraceSeconds int `json:"handoff_grace_seconds"`
		ParkTTLSeconds      int `json:"park_ttl_seconds"`
	}
	var park struct {
		Token string `json:"token"`
	}
	in := any(&park)
	if kind == "bundle_update.prepare" {
		in = &wait
	}
	if len(input) > 0 && json.Unmarshal(input, in) != nil {
		return refuse(fmt.Sprintf("invalid %s input", kind))
	}
	switch kind {
	case "bundle_update.prepare":
		if wait.HandoffGraceSeconds < 0 || wait.HandoffGraceSeconds > proto.MaxNodeUpdateHandoffGraceSeconds {
			return refuse("handoff_grace_seconds out of range")
		}
		if wait.ParkTTLSeconds < 0 || wait.ParkTTLSeconds > int(maxBundleParkTTL/time.Second) {
			return refuse("park_ttl_seconds out of range")
		}
		token, err := u.prepare(ctx, time.Duration(wait.HandoffGraceSeconds)*time.Second, time.Duration(wait.ParkTTLSeconds)*time.Second)
		if err != nil {
			return refuse(err.Error())
		}
		return map[string]any{"ok": true, "parked": true, "token": token}, nil, true
	case "bundle_update.cancel":
		return map[string]any{"ok": true, "canceled": u.cancel(park.Token)}, nil, true
	default: // commit_exit
		exit, err := u.commitExit(park.Token)
		if err != nil {
			return refuse(err.Error())
		}
		return map[string]any{"ok": true, "exiting": true}, exit, true
	}
}
