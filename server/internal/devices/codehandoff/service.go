// Package codehandoff is the manager's side of code handoffs (docs/server/code-handoff.md): it takes one commit's
// files from the computer that has the repository to one other computer, brings the changes back and has the copy
// deleted. The nodes decide what may leave, be opened, be stored and be deleted (internal/node/workspace/codehandoff);
// this package keeps where each handoff stands, carries the packages in memory and repeats a step until the computer
// it is for has confirmed it.
//
//persona:layer application
package codehandoff

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Nodes are the computers this manager carries.
type Nodes interface {
	Call(ctx context.Context, machine, method string, params, out any) error
	// Computer is a machine as the owner knows it; ok is false when there is none.
	Computer(machine string) (c devicewire.CodeHandoffComputer, ok bool)
	// Capable reports whether the machine's node knows code handoffs.
	Capable(machine string) bool
}

// Store keeps the handoffs (db.DB).
type Store interface {
	AddCodeHandoff(ctx context.Context, h db.CodeHandoff) error
	UpdateCodeHandoff(ctx context.Context, h db.CodeHandoff) (bool, error)
	CodeHandoff(ctx context.Context, id string) (db.CodeHandoff, bool, error)
	CodeHandoffs(ctx context.Context, limit int) ([]db.CodeHandoff, error)
}

const (
	shown        = 200 // closed handoffs a list shows
	settleEvery  = time.Minute
	settleAtOnce = 2 // handoffs carried at the same time in the background
	quickStep    = time.Minute
	longStep     = 15 * time.Minute    // packing, unpacking, storing or deleting a large copy
	consentLasts = 30 * 24 * time.Hour // how long the owner's yes covers the same request
	saveStep     = 10 * time.Second    // for a write that must happen although the caller has gone
	idBytes      = (len("ho_0123456789abcdef01234567") - len("ho_")) / 2
)

// Service runs one manager's handoffs.
type Service struct {
	nodes Nodes
	store Store
	logf  func(format string, args ...any)
	now   func() time.Time

	mu   sync.Mutex
	held map[string]chan struct{}
}

// New makes the service; a nil store refuses every handoff.
func New(nodes Nodes, store Store, logf func(format string, args ...any)) *Service {
	return &Service{nodes: nodes, store: store, logf: logf, now: time.Now, held: map[string]chan struct{}{}}
}

// handoff is a row with its detail decoded.
type handoff struct {
	row db.CodeHandoff
	detail
}

type detail struct {
	Grant      wire.CodeHandoffGrant        `json:"grant"`
	Caller     devicewire.CodeHandoffCaller `json:"caller"`
	Life       time.Duration                `json:"life"`
	Repository string                       `json:"repository"`
	Root       string                       `json:"root"`
	Remote     string                       `json:"remote,omitempty"`
	Within     string                       `json:"within,omitempty"`
	Commit     string                       `json:"commit"`
	Dirs       []string                     `json:"dirs"`
	Exclude    []string                     `json:"exclude,omitempty"`
	// ConfirmedAt is when the owner allowed this very handoff; zero when an earlier yes covered it.
	ConfirmedAt time.Time `json:"confirmed_at,omitzero"`
	// Withdrawn: the owner took that yes back.
	Withdrawn bool                    `json:"withdrawn,omitempty"`
	Sent      wire.CodeHandoffPackage `json:"sent"`
	Path      string                  `json:"path,omitempty"`

	Reason      devicewire.CodeHandoffReason `json:"reason,omitempty"`
	Unreturned  int                          `json:"unreturned,omitempty"`
	DropIgnored bool                         `json:"drop_ignored,omitempty"`

	Returned      *devicewire.CodeHandoffResult   `json:"returned,omitempty"`
	Proof         wire.CodeHandoffPurgeProof      `json:"proof,omitempty"`
	ContentDigest string                          `json:"content_digest,omitempty"`
	Deleted       *devicewire.CodeHandoffDeletion `json:"deleted,omitempty"`
	Failed        bool                            `json:"failed,omitempty"`
	Error         string                          `json:"error,omitempty"`
}

func (h *handoff) phase() devicewire.CodeHandoffPhase {
	return devicewire.CodeHandoffPhase(h.row.Phase)
}
func (h *handoff) is(phases ...devicewire.CodeHandoffPhase) bool {
	return slices.Contains(phases, h.phase())
}
func (h *handoff) set(p devicewire.CodeHandoffPhase) { h.row.Phase = string(p) }
func (h *handoff) source() string                    { return string(h.Grant.SourceID) }
func (h *handoff) target() string                    { return string(h.Grant.TargetID) }

func refuse(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// refused is the code of a node's answer that no repetition changes; "" for a lost connection, a timeout or a busy
// node, after which the same step is tried again.
func refused(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) && strings.HasPrefix(re.Code, "code_handoff_") && re.Code != wire.CodeHandoffBusy {
		return re.Code
	}
	return ""
}

var errNoStore = errors.New("code handoffs need the manager's database; nothing was sent")

// hold gives one handoff to one step at a time.
func (s *Service) hold(ctx context.Context, id string) (func(), error) {
	for {
		s.mu.Lock()
		busy := s.held[id]
		if busy == nil {
			done := make(chan struct{})
			s.held[id] = done
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.held, id)
				s.mu.Unlock()
				close(done)
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func decode(row db.CodeHandoff) (*handoff, error) {
	h := &handoff{row: row}
	if err := json.Unmarshal(row.Detail, &h.detail); err != nil {
		return nil, fmt.Errorf("code handoff %s: %w", row.ID, err)
	}
	return h, nil
}

func (s *Service) load(ctx context.Context, id string) (*handoff, error) {
	if s.store == nil {
		return nil, errNoStore
	}
	row, ok, err := s.store.CodeHandoff(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refuse(wire.CodeHandoffUnknown, "there is no code handoff %q", id)
	}
	return decode(row)
}

// save writes h although the call that led here may be over: what a node did is not forgotten.
func (s *Service) save(ctx context.Context, h *handoff) error {
	raw, err := json.Marshal(h.detail)
	if err != nil {
		return err
	}
	h.row.Detail = raw
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveStep)
	defer cancel()
	ok, err := s.store.UpdateCodeHandoff(ctx, h.row)
	if err != nil {
		return err
	}
	if !ok {
		return refuse(wire.CodeHandoffBusy, "the handoff changed meanwhile; look at it again")
	}
	h.row.Revision++
	return nil
}

func (s *Service) list(ctx context.Context) ([]*handoff, error) {
	if s.store == nil {
		return nil, nil
	}
	rows, err := s.store.CodeHandoffs(ctx, shown)
	if err != nil {
		return nil, err
	}
	out := make([]*handoff, 0, len(rows))
	for _, row := range rows {
		h, err := decode(row)
		if err != nil {
			s.logf("%v", err)
			continue
		}
		out = append(out, h)
	}
	return out, nil
}

// List is every open handoff and the latest closed ones, newest first.
func (s *Service) List(ctx context.Context) ([]devicewire.CodeHandoffView, error) {
	all, err := s.list(ctx)
	views := make([]devicewire.CodeHandoffView, 0, len(all))
	for _, h := range all {
		views = append(views, s.view(h))
	}
	return views, err
}

// ListFor is List as one caller may see it: the owner and the assistant's conversations see all, an Agent what it sent
// and the copy it works in.
func (s *Service) ListFor(ctx context.Context, c devicewire.CodeHandoffCaller) ([]devicewire.CodeHandoffView, error) {
	all, err := s.list(ctx)
	var views []devicewire.CodeHandoffView
	for _, h := range all {
		if h.may(c, true) == nil {
			views = append(views, s.view(h))
		}
	}
	return views, err
}

func (s *Service) computer(id string) devicewire.CodeHandoffComputer {
	if c, ok := s.nodes.Computer(id); ok {
		return c
	}
	return devicewire.CodeHandoffComputer{ID: wireids.MachineID(id), Name: id}
}

func (s *Service) view(h *handoff) devicewire.CodeHandoffView {
	v := devicewire.CodeHandoffView{ID: h.Grant.ID, Phase: h.phase(), Reason: h.Reason, TodoID: h.Grant.TodoID,
		Source: s.computer(h.source()), Target: s.computer(h.target()), Repository: h.Repository, Remote: h.Remote, Commit: h.Commit, Dirs: h.Dirs, Exclude: h.Exclude,
		Access: string(h.Grant.Access), Delegate: h.Grant.Delegate, Files: h.Sent.Files, Bytes: h.Sent.Bytes, Omitted: h.Sent.Omitted,
		Unreturned: h.Unreturned, Returned: h.Returned, Deleted: h.Deleted, Error: h.Error, CreatedAt: h.row.CreatedAt, ExpiresAt: h.Grant.ExpiresAt,
		Remembered: s.remembered(h),
		CanReturn:  h.mayReturn(),
		CanRevoke:  h.mayRevoke() || s.remembered(h),
		CanDiscard: h.is(devicewire.CodeHandoffClosed)}
	if h.is(devicewire.CodeHandoffSent) {
		v.Path = h.Path
	}
	return v
}

// mayRevoke: there is access to end. A return under way is included until its changes are stored: a copy that cannot be
// collected must not keep itself open that way.
func (h *handoff) mayRevoke() bool {
	return h.is(devicewire.CodeHandoffPreparing, devicewire.CodeHandoffSent) || h.is(devicewire.CodeHandoffReturning) && h.Returned == nil && h.Reason == ""
}

// remembered: the owner allowed h itself, lately, and has not taken that back.
func (s *Service) remembered(h *handoff) bool {
	return !h.ConfirmedAt.IsZero() && !h.Withdrawn && s.now().Sub(h.ConfirmedAt) < consentLasts
}

func (h *handoff) mayReturn() bool {
	return h.Returned == nil && (h.is(devicewire.CodeHandoffSent) || h.is(devicewire.CodeHandoffClosed) && h.Grant.Access == wire.CodeHandoffEdit)
}

// Holding is the open handoff whose copy cwd on machine is in: a session there works under its grant.
func (s *Service) Holding(ctx context.Context, machine, cwd string) (v devicewire.CodeHandoffView, ok bool, err error) {
	if cwd == "" || !strings.Contains(cwd, "ho_") {
		return v, false, nil
	}
	all, err := s.list(ctx)
	for _, h := range all {
		if h.target() == machine && strings.Contains(strings.ReplaceAll(cwd, `\`, "/")+"/", "/"+h.row.ID+"/") {
			return s.view(h), true, nil
		}
	}
	return v, false, err
}

// may refuses a caller a step of h: the owner and the assistant's conversations may do any, an Agent only on what it
// sent, and the Agent that works in the copy may only return it.
func (h *handoff) may(c devicewire.CodeHandoffCaller, returning bool) error {
	switch {
	case c == (devicewire.CodeHandoffCaller{}), c.Assistant:
		return nil
	case c.Session != "" && c.Machine == h.Caller.Machine && c.Session == h.Caller.Session:
		return nil
	case returning && string(c.Machine) == h.target() && h.Path != "" && (c.Cwd == h.Path || strings.HasPrefix(strings.ReplaceAll(c.Cwd, `\`, "/"), strings.ReplaceAll(h.Path, `\`, "/")+"/")):
		return nil
	}
	return refuse(wire.CodeHandoffDenied, "only whoever sent a handoff, or the Agent working in it, may do that")
}

// Send checks a new handoff, has the owner confirm it when nothing they allowed covers it, and carries it to the other
// computer. A handoff whose transfer was cut off is answered as preparing and goes on by itself.
func (s *Service) Send(ctx context.Context, req devicewire.CodeHandoffSend) (devicewire.CodeHandoffView, error) {
	var none devicewire.CodeHandoffView
	if s.store == nil {
		return none, errNoStore
	}
	for _, m := range []string{string(req.Source), string(req.Target)} {
		c, ok := s.nodes.Computer(m)
		switch {
		case !ok:
			return none, refuse(wire.CodeHandoffUnknown, "there is no computer %q", m)
		case !c.Online:
			return none, fmt.Errorf("%s is offline; nothing was sent", c.Name)
		case !s.nodes.Capable(m):
			return none, refuse(wire.CodeHandoffUnsupported, "Persona on %s is too old for code handoffs: update it there", c.Name)
		}
	}
	req.Life = cmp.Or(req.Life, wire.CodeHandoffDefaultLife)
	if req.Life < time.Second || req.Life > wire.CodeHandoffMaxLife {
		return none, refuse(wire.CodeHandoffDenied, "a handoff lasts at most %d days", int(wire.CodeHandoffMaxLife.Hours())/24)
	}
	now := s.now().UTC()
	h := &handoff{row: db.CodeHandoff{ID: newID(), CreatedAt: now}, detail: detail{Caller: req.Caller, Life: req.Life, Exclude: req.Exclude}}
	h.set(devicewire.CodeHandoffPreparing)
	h.Grant = wire.CodeHandoffGrant{ID: wire.CodeHandoffID(h.row.ID), TodoID: req.TodoID, SourceID: req.Source, TargetID: req.Target,
		Access: wire.CodeHandoffAccess(req.Access), Delegate: req.Delegate, ExpiresAt: now.Add(req.Life).Truncate(time.Second),
		MaxBytes: cmp.Or(req.MaxBytes, wire.CodeHandoffDefaultBytes)}
	if !req.Caller.Assistant { // an Agent hands off the repository it works in and no other
		if h.Within = req.Caller.Cwd; h.Within == "" {
			return none, refuse(wire.CodeHandoffNoAccess, "Persona cannot tell which repository this Agent works in; nothing was sent")
		}
	}
	if err := s.call(ctx, h.source(), longStep, wire.MethodCodeHandoffPack, wire.CodeHandoffPackRequest{Grant: h.Grant,
		Repository: req.Repository, Commit: cmp.Or(req.Commit, "HEAD"), Dirs: req.Dirs, Exclude: h.Exclude, Within: h.Within, Check: true}, &h.Sent); err != nil {
		return none, err
	}
	h.Root, h.Remote, h.Commit, h.Dirs, h.Repository = h.Sent.Root, h.Sent.Remote, h.Sent.Commit, h.Sent.Dirs, baseName(h.Sent.Root)
	covered, err := s.covered(ctx, h)
	if err != nil {
		return none, err
	}
	// Without a remote nothing shows that this Agent may read the repository, so the owner says so each time.
	if !covered || h.Remote == "" && !req.Caller.Assistant {
		if req.Confirm == nil {
			return none, refuse(wire.CodeHandoffDenied, "the owner has to confirm this handoff first; nothing was sent")
		}
		if err := req.Confirm(s.view(h)); err != nil {
			return none, err
		}
		h.ConfirmedAt = s.now().UTC()
	}
	if req.Allowed != nil {
		if err := req.Allowed(); err != nil {
			return none, err
		}
	}
	raw, err := json.Marshal(h.detail)
	if err != nil {
		return none, err
	}
	h.row.Detail, h.row.TodoID, h.row.SourceMachine, h.row.TargetMachine, h.row.ExpiresAt = raw, string(req.TodoID), h.source(), h.target(), h.Grant.ExpiresAt
	if err := s.store.AddCodeHandoff(ctx, h.row); err != nil {
		return none, err
	}
	return s.advance(ctx, h.row.ID, nil)
}

func baseName(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	return p[strings.LastIndex(p, "/")+1:]
}

func newID() string {
	raw := make([]byte, idBytes)
	_, _ = rand.Read(raw)
	return "ho_" + hex.EncodeToString(raw)
}

// covered reports whether the owner allowed the same or more for this repository and computer lately, and did not
// take it back.
func (s *Service) covered(ctx context.Context, h *handoff) (bool, error) {
	all, err := s.list(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(all, func(was *handoff) bool {
		return s.remembered(was) && was.sameRoute(h) && was.Life >= h.Life && was.Grant.MaxBytes >= h.Grant.MaxBytes &&
			(was.Grant.Access == wire.CodeHandoffEdit || h.Grant.Access == wire.CodeHandoffRead) && (was.Grant.Delegate || !h.Grant.Delegate) &&
			!slices.ContainsFunc(h.Dirs, func(d string) bool { return !withinAny(d, was.Dirs) }) &&
			!slices.ContainsFunc(was.Exclude, func(x string) bool { return !withinAny(x, h.Exclude) })
	}), nil
}

// sameRoute: the same repository, by its folder and its remote, to the same computer.
func (h *handoff) sameRoute(o *handoff) bool {
	return h.source() == o.source() && h.target() == o.target() && h.Root == o.Root && h.Remote == o.Remote
}

// withdraw takes back every yes that covers handoffs on h's route, whichever of them it was given to.
func (s *Service) withdraw(ctx context.Context, h *handoff) error {
	all, err := s.list(ctx)
	if err != nil {
		return err
	}
	for _, was := range all {
		if was.row.ID == h.row.ID || !was.sameRoute(h) {
			continue
		}
		for try := 0; was.ConfirmedAt != (time.Time{}) && !was.Withdrawn; try++ {
			was.Withdrawn = true
			if err = s.save(ctx, was); err == nil {
				break
			}
			if try == 5 {
				return fmt.Errorf("an earlier yes could not be taken back: %w", err)
			}
			if was, err = s.load(ctx, was.row.ID); err != nil { // another step wrote it meanwhile
				return err
			}
		}
	}
	h.Withdrawn = true
	return nil
}

func withinAny(p string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return d == "." || p == d || strings.HasPrefix(p, d+"/") })
}

// Return brings the changes back and then has the copy deleted.
func (s *Service) Return(ctx context.Context, id string, c devicewire.CodeHandoffCaller, dropIgnored bool) (devicewire.CodeHandoffView, error) {
	return s.advance(ctx, id, func(h *handoff) error {
		if err := h.may(c, true); err != nil {
			return err
		}
		if h.Returned != nil || h.is(devicewire.CodeHandoffReturning) { // asked again: go on with it
			return nil
		}
		if !h.mayReturn() {
			return refuse(wire.CodeHandoffClosed, "there is nothing to take back from this handoff (%s)", h.phase())
		}
		h.DropIgnored = dropIgnored
		h.set(devicewire.CodeHandoffReturning)
		return nil
	})
}

// Revoke ends the access now and takes back the owner's yes for this repository and computer. Changes nobody took back
// are kept, closed, until they are taken back or given up. After the end it only takes the yes back.
func (s *Service) Revoke(ctx context.Context, id string, c devicewire.CodeHandoffCaller) (devicewire.CodeHandoffView, error) {
	return s.advance(ctx, id, func(h *handoff) error {
		if err := h.may(c, false); err != nil {
			return err
		}
		if err := s.withdraw(ctx, h); err != nil {
			return err
		}
		if h.mayRevoke() {
			h.Reason = devicewire.CodeHandoffRevoked
			h.set(devicewire.CodeHandoffClosing)
		}
		return nil
	})
}

// Discard gives the changes of a closed copy up and deletes it. Only the owner may: nothing keeps them afterwards.
func (s *Service) Discard(ctx context.Context, id string) (devicewire.CodeHandoffView, error) {
	return s.advance(ctx, id, func(h *handoff) error {
		if h.is(devicewire.CodeHandoffDeleting, devicewire.CodeHandoffDeleted) && h.Proof == wire.CodeHandoffPurgeDiscard {
			return nil
		}
		if !h.is(devicewire.CodeHandoffClosed) {
			return refuse(wire.CodeHandoffClosed, "only a closed copy's changes can be given up")
		}
		h.Proof = wire.CodeHandoffPurgeDiscard
		h.set(devicewire.CodeHandoffDeleting)
		return nil
	})
}

// Run closes what expired and repeats what a computer has not confirmed, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(settleEvery)
	defer t.Stop()
	for {
		s.Settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Settle takes one look at every open handoff.
func (s *Service) Settle(ctx context.Context) {
	all, err := s.list(ctx)
	if err != nil {
		s.logf("code handoffs: %v", err)
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, settleAtOnce)
	for _, h := range all {
		expired := h.is(devicewire.CodeHandoffPreparing, devicewire.CodeHandoffSent) && !s.now().Before(h.Grant.ExpiresAt)
		if !expired && !h.is(devicewire.CodeHandoffPreparing, devicewire.CodeHandoffReturning, devicewire.CodeHandoffClosing, devicewire.CodeHandoffDeleting) {
			continue
		}
		if !s.computer(h.target()).Online && !s.computer(h.source()).Online {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if _, err := s.advance(ctx, h.row.ID, s.expire); err != nil && ctx.Err() == nil {
				s.logf("code handoff %s: %v", h.row.ID, err)
			}
		})
	}
	wg.Wait()
}

func (s *Service) expire(h *handoff) error {
	if h.is(devicewire.CodeHandoffPreparing, devicewire.CodeHandoffSent) && !s.now().Before(h.Grant.ExpiresAt) {
		h.Reason = devicewire.CodeHandoffExpired
		h.set(devicewire.CodeHandoffClosing)
	}
	return nil
}

func (s *Service) call(ctx context.Context, machine string, within time.Duration, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	if err := s.nodes.Call(ctx, machine, method, params, out); err != nil {
		return fmt.Errorf("%s: %w", s.computer(machine).Name, err)
	}
	return nil
}
