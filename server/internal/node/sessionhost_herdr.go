package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// herdrSessionHost is the pty session host (sessionhost.KindPTY): the terminal Agents running in herdr panes, as one
// inventory with the stdio host's headless sessions, so a hot handover lists, digests and verifies them too. herdr's
// server holds every pane in a process of its own, so a node that exits leaves them running; this adapter only
// reports them and checks that each is still the same pane after the handover.
//
// The facts: a session is one pane with a detected agent; its Conv is the pane id as the host hands it out (bare for
// the own server, "@<session>:<id>" for a named one), its Runtime "terminal:<agent>", its child the pane's shell (pid
// and start mark: a herdr server that restarted, R4 of the design, gave the pane a new shell, and Verify sees a
// different process), and its AdapterBlob the pane id and the herdr session name. Detach has nothing to let go of,
// Attach is a new herdr client of the pane, Probe asks herdr for the pane and Release closes it.
//
// OutSeq is the screen sequence: a pane has no output journal, and an attached client starts from a full redraw, so
// the sequence carries on across attachments (the cursor it was attached at plus herdr's frame sequence) instead of
// resuming bytes. InSeq is the last input this node typed into the pane, so a queue replayed after a handover or a
// rollback types nothing twice.
type herdrSessionHost struct {
	src herdrPaneSource
	// startMark reads a process's start mark (procinfo.StartMark); tests replace it.
	startMark func(pid int) string

	mu      sync.Mutex
	cursors map[sessionhost.ConvID]sessionhost.Cursor
}

// herdrPaneSource is what the pty session host needs of herdr; herdrPanes is the one over the node's herdr host.
type herdrPaneSource interface {
	// agentPanes are the panes with a detected, usable agent, across the own server and the named sessions.
	agentPanes(ctx context.Context) ([]host.Agent, error)
	// ownSession is the name of the herdr session the node's own server runs as (its panes' ids are bare).
	ownSession() string
	// paneShell is the pane's shell pid (0 when herdr reports none) and the server instance it runs under; found is
	// false when herdr no longer has the pane.
	paneShell(ctx context.Context, pane string) (pid int, server string, found bool, err error)
	// observe streams the pane's screen to fn until ctx ends or herdr stops.
	observe(ctx context.Context, pane string, fn func(host.Frame)) error
	// sendText types text into the pane.
	sendText(ctx context.Context, pane, text string) error
	// closePane closes the pane, ending what runs in it.
	closePane(ctx context.Context, pane string) error
}

// herdrPaneBlob is a pty session's AdapterBlob: the pane id in its herdr server and that server's session name.
type herdrPaneBlob struct {
	Pane    string `json:"pane"`
	Session string `json:"session"`
}

// herdrRuntimePrefix starts a terminal Agent's Runtime.
const herdrRuntimePrefix = "terminal:"

var _ sessionhost.Host = (*herdrSessionHost)(nil)

// newHerdrSessionHost is the pty session host over src.
func newHerdrSessionHost(src herdrPaneSource) *herdrSessionHost {
	return &herdrSessionHost{src: src, startMark: procinfo.StartMark, cursors: map[sessionhost.ConvID]sessionhost.Cursor{}}
}

func (h *herdrSessionHost) Kind() sessionhost.Kind { return sessionhost.KindPTY }

// Launch is not this host's: a terminal Agent starts through the node's start path (host.Launcher), which picks the
// pane, types the command and waits for the agent.
func (h *herdrSessionHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("herdr session host: terminal Agents start through the node's start path")
}

// List is every pane herdr holds with a detected agent, from herdr's own answers. A pane that closed between the
// listing and its shell lookup is left out: it is no longer held.
func (h *herdrSessionHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	agents, err := h.src.agentPanes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sessionhost.Hosted, 0, len(agents))
	for _, a := range agents {
		if a.Agent == "" || a.RestoreFailed || a.PaneID == "" {
			continue
		}
		pid, server, found, err := h.src.paneShell(ctx, a.PaneID)
		if err != nil {
			return nil, fmt.Errorf("herdr pane %s: %w", a.PaneID, err)
		}
		if !found {
			continue
		}
		session, bare := herdr.SplitID(a.PaneID)
		if session == "" {
			session = h.src.ownSession()
		}
		blob, err := json.Marshal(herdrPaneBlob{Pane: bare, Session: session})
		if err != nil {
			return nil, err
		}
		conv := sessionhost.ConvID(a.PaneID)
		cur := h.cursor(conv)
		out = append(out, sessionhost.Hosted{
			Conv: conv, Runtime: herdrRuntimePrefix + a.Agent, HostImpl: sessionhost.ImplHerdr,
			HostStart: server, ChildPID: pid, ChildStart: h.mark(pid),
			OutSeq: cur.OutSeq, InSeq: cur.InSeq, Phase: sessionhost.PhaseRunning, AdapterBlob: blob,
		})
	}
	return out, nil
}

// Attach becomes a client of the pane again from cursor: the pane must still be there, its screen comes as frames
// numbered after cursor.OutSeq, and inputs at or below cursor.InSeq are dropped.
func (h *herdrSessionHost) Attach(ctx context.Context, ref sessionhost.Ref, cursor sessionhost.Cursor) (sessionhost.Stream, error) {
	_, _, found, err := h.src.paneShell(ctx, string(ref.Conv))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("herdr pane %s is gone", ref.Conv)
	}
	h.advance(ref.Conv, cursor.OutSeq, cursor.InSeq)
	return &herdrPaneStream{h: h, conv: ref.Conv, base: h.cursor(ref.Conv).OutSeq}, nil
}

// Detach lets go of nothing (herdr keeps the pane whoever is attached) and returns where this node's clients stood.
func (h *herdrSessionHost) Detach(ref sessionhost.Ref) (sessionhost.Cursor, error) {
	return h.cursor(ref.Conv), nil
}

// Probe asks herdr for the pane: alive with its shell while herdr has it; a pane herdr no longer has is neither alive
// nor exited with evidence, so a handover that lost it fails its verification.
func (h *herdrSessionHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	pid, _, found, err := h.src.paneShell(ctx, string(ref.Conv))
	if err != nil || !found {
		return sessionhost.Health{}, err
	}
	cur := h.cursor(ref.Conv)
	return sessionhost.Health{Alive: true, ChildPID: pid, ChildStart: h.mark(pid), OutSeq: cur.OutSeq, InSeq: cur.InSeq}, nil
}

// Release closes the pane. A pane already gone is released.
func (h *herdrSessionHost) Release(ctx context.Context, ref sessionhost.Ref, _ string) error {
	if _, _, found, err := h.src.paneShell(ctx, string(ref.Conv)); err == nil && !found {
		h.forget(ref.Conv)
		return nil
	}
	if err := h.src.closePane(ctx, string(ref.Conv)); err != nil {
		return err
	}
	h.forget(ref.Conv)
	return nil
}

func (h *herdrSessionHost) mark(pid int) string {
	if pid <= 0 {
		return ""
	}
	return h.startMark(pid)
}

func (h *herdrSessionHost) cursor(conv sessionhost.ConvID) sessionhost.Cursor {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cursors[conv]
}

// advance moves the pane's cursor forward, never back.
func (h *herdrSessionHost) advance(conv sessionhost.ConvID, out, in uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cur := h.cursors[conv]
	h.cursors[conv] = sessionhost.Cursor{OutSeq: max(cur.OutSeq, out), InSeq: max(cur.InSeq, in)}
}

func (h *herdrSessionHost) forget(conv sessionhost.ConvID) {
	h.mu.Lock()
	delete(h.cursors, conv)
	h.mu.Unlock()
}

// herdrPaneStream is one herdr client of a pane. Its screen starts on the first Next (a full redraw, then changes);
// Close ends the client and leaves the pane running.
type herdrPaneStream struct {
	h    *herdrSessionHost
	conv sessionhost.ConvID
	base uint64 // the screen sequence the stream was attached at: herdr's frame sequences are added to it

	once   sync.Once
	cancel context.CancelFunc
	frames chan sessionhost.Frame
	done   chan struct{}
	err    error // why the observer stopped, once done is closed
}

var _ sessionhost.Stream = (*herdrPaneStream)(nil)

func (s *herdrPaneStream) start() {
	s.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		s.frames = make(chan sessionhost.Frame, 16)
		s.done = make(chan struct{})
		go func() {
			defer close(s.done)
			err := s.h.src.observe(ctx, string(s.conv), func(f host.Frame) {
				if f.Seq <= 0 {
					return
				}
				data, err := base64.StdEncoding.DecodeString(f.Data) // herdr sends a frame's bytes in base64
				if err != nil {
					data = []byte(f.Data)
				}
				frame := sessionhost.Frame{Seq: s.base + uint64(f.Seq), Data: data}
				select {
				case s.frames <- frame:
				case <-ctx.Done():
				}
			})
			if err == nil {
				err = io.EOF
			}
			s.err = err
		}()
	})
}

// Next is the next screen frame, numbered after the cursor the stream was attached at.
func (s *herdrPaneStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	s.start()
	select {
	case f := <-s.frames:
		s.h.advance(s.conv, f.Seq, 0)
		return f, nil
	case <-s.done:
		select {
		case f := <-s.frames:
			s.h.advance(s.conv, f.Seq, 0)
			return f, nil
		default:
		}
		return sessionhost.Frame{}, s.err
	case <-ctx.Done():
		return sessionhost.Frame{}, ctx.Err()
	}
}

// Write types one input into the pane once: an input at or below the last one typed is dropped.
func (s *herdrPaneStream) Write(ctx context.Context, in sessionhost.Input) error {
	if in.Seq != 0 && in.Seq <= s.h.cursor(s.conv).InSeq {
		return nil
	}
	if err := s.h.src.sendText(ctx, string(s.conv), string(in.Data)); err != nil {
		return err
	}
	s.h.advance(s.conv, 0, in.Seq)
	return nil
}

// Close ends this client; the pane keeps running.
func (s *herdrPaneStream) Close() error {
	s.once.Do(func() {}) // a stream never read starts no observer
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	return nil
}

// herdrPanes is herdrPaneSource over the node's herdr host and the named sessions it drives.
type herdrPanes struct{ h *herdrHost }

func (p herdrPanes) agentPanes(ctx context.Context) ([]host.Agent, error) { return p.h.Agents(ctx) }

func (p herdrPanes) ownSession() string { return p.h.ownSession() }

// paneShell takes a pane of a named session that stopped for a pane herdr no longer has.
func (p herdrPanes) paneShell(ctx context.Context, pane string) (int, string, bool, error) {
	t, err := p.h.target(ctx, pane)
	if errors.Is(err, errNoSuchSession) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	pid, _, err := t.c.PaneShellProcesses(ctx, t.id)
	if herdr.IsErrorCode(err, "pane_not_found") {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return pid, t.c.ServerID(), true, nil
}

func (p herdrPanes) observe(ctx context.Context, pane string, fn func(host.Frame)) error {
	ref := host.PaneRef{Kind: host.Herdr, ID: pane}
	cols, rows, err := p.h.PaneSize(ctx, ref)
	if err != nil {
		return err
	}
	return p.h.Observe(ctx, ref, cols, rows, fn)
}

func (p herdrPanes) sendText(ctx context.Context, pane, text string) error {
	return p.h.SendText(ctx, host.PaneRef{Kind: host.Herdr, ID: pane}, text)
}

func (p herdrPanes) closePane(ctx context.Context, pane string) error {
	t, err := p.h.target(ctx, pane)
	if err != nil {
		return err
	}
	return t.c.PaneClose(ctx, t.id)
}

// handoverSessionHosts is the one registration point of the session hosts a handover coordinator lists: the stdio
// host first, then the pty host over herdr when the node drives herdr. Every handover.Coordinator a node builds (the
// exit's Run, the next node's Resume, a rollback's TakeBack) must list the same hosts, or the verification sees the
// other side's panes as missing or unexpected.
func handoverSessionHosts(stdio sessionhost.Host, herdrs *herdrHost) []sessionhost.Host {
	hosts := []sessionhost.Host{stdio}
	if herdrs != nil {
		hosts = append(hosts, newHerdrSessionHost(herdrPanes{h: herdrs}))
	}
	return hosts
}
