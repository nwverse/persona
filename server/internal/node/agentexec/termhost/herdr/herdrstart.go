package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Server owns classic Herdr startup, recovery and installation for one connection.
type Server struct {
	starter   Starter
	installer Installer
	logger    *log.Logger
}

func NewServer(logger *log.Logger) Server { return Server{logger: logger} }

// Configure applies only settings present in this handshake.
func (n *Server) Configure(autostart, autoinstall *bool) {
	if autostart != nil {
		n.starter.SetAutostart(*autostart)
	}
	if autoinstall != nil {
		n.installer.SetAuto(*autoinstall)
	}
}

func (n *Server) logf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}

// LaunchProcess and Find are replaced by process fixtures before starting a test node.
var LaunchProcess = LaunchServer
var Find func(context.Context, string) string

type classicServer interface{ Client() *classicherdr.Client }

func Running(ctx context.Context, hosts *host.Registry) (bool, bool) {
	h, ok := hosts.Get(host.Herdr).(classicServer)
	if !ok || h.Client() == nil {
		return false, false
	}
	return Probe(ctx, h.Client().Socket, nil)
}

func Alive(ctx context.Context, sock string) bool {
	running, _ := Probe(ctx, sock, nil)
	return running
}

// herdrStartBlocked checks a stopped server against the same policy and binary
// lookup as ensureHerdr. A placement probe must not start or install anything.
func (n *Server) herdrStartBlocked(ctx context.Context, hosts *host.Registry) bool {
	if n.starter.AutostartOff() {
		return true
	}
	h, ok := hosts.Get(host.Herdr).(classicServer)
	if !ok || h.Client() == nil || n.installer.Auto() {
		return false
	}
	return Find(ctx, h.Client().Bin) == "" && ctx.Err() == nil
}

// Ensure starts herdr when the engine is enabled, the default host has a client and autostart is on.
func (n *Server) Ensure(ctx context.Context, hosts *host.Registry, why string) error {
	h, ok := hosts.Get(host.Herdr).(classicServer)
	if !ok || h.Client() == nil || n.starter.AutostartOff() {
		return nil
	}
	return n.startOrInstallHerdr(ctx, h, why, n.installer.Auto())
}

type startResult struct {
	Running bool `json:"running"`
}

// StartServer is herdr.server.start: the user pressed Start.
func (n *Server) StartServer(ctx context.Context, hosts *host.Registry, enabled bool) (*startResult, error) {
	if !enabled {
		return nil, fmt.Errorf("这台电脑没有启用 herdr 引擎")
	}
	h, ok := hosts.Get(host.Herdr).(classicServer)
	if !ok || h.Client() == nil {
		return nil, fmt.Errorf("这台电脑没有 herdr")
	}
	if err := n.startOrInstallHerdr(ctx, h, "the user asked for it", true); err != nil {
		return nil, err
	}
	return &startResult{Running: Alive(ctx, h.Client().Socket)}, nil
}

// startHerdr starts the server unless it answers already; herdr.Starter lets one start through at a time.
func (n *Server) startHerdr(ctx context.Context, h classicServer, why string) error {
	c := h.Client()
	start, err := n.starter.Begin(ctx, c.Socket, why, n.logf)
	if start == nil {
		return err
	}
	defer start.Release()
	bin := Find(ctx, c.Bin)
	if bin == "" {
		n.logf("herdr: not running and not installed, not started (%s)", why)
		return ErrNotInstalled
	}
	start.Launching(bin, c.Session, why, n.logf)
	exited, err := LaunchProcess(ctx, bin, c.Socket)
	if err != nil {
		n.logf("herdr: could not start: %v", err)
		return err
	}
	return start.Await(ctx, exited, n.logf)
}

// AtStart starts herdr once the node serves, after a reboot, waiting for the hub's autostart word.
func (n *Server) AtStart(ctx context.Context, ensure func(context.Context, string) error) {
	select {
	case <-n.starter.SaidCh():
	case <-time.After(StartWait):
	case <-ctx.Done():
		return
	}
	if err := ensure(ctx, "node started"); err != nil && !errors.Is(err, ErrNotInstalled) &&
		!errors.Is(err, errHerdrInstalling) {
		n.logf("herdr: not started at node start: %v", err)
	}
}

// StopUnusedHerdr stops the self-started server when nothing is open in it.
func (n *Server) StopUnusedHerdr(ctx context.Context) {
	n.starter.StopUnused(ctx, n.logf)
}

func (s *Starter) StopUnused(ctx context.Context, logf func(string, ...any)) {
	s.Lock()
	defer s.Unlock()
	sock := s.StartedSocketLocked()
	if sock == "" {
		return
	}
	c := &classicherdr.Client{Bin: "herdr", Socket: sock}
	panes, err := c.PaneCount(ctx)
	switch {
	case err != nil:
		logf("herdr: the server this node started (%s) did not say what is open in it, left running: %v", sock, err)
		return
	case panes > 0:
		logf("herdr: the server this node started (%s) has %d panes, left running", sock, panes)
		return
	}
	if err := c.ServerStop(ctx); err != nil {
		logf("herdr: could not stop the unused server this node started (%s): %v", sock, err)
		return
	}
	s.SetStartedSocketLocked("")
	logf("herdr: stopped the server this node started (%s): nothing was open in it", sock)
}

type serverStatus struct {
	Running      bool   `json:"running"`
	Known        bool   `json:"known"`
	Installing   bool   `json:"installing"`
	InstallError string `json:"install_error"`
	StartBlocked *bool  `json:"start_blocked,omitempty"`
}

// Status reports a failed or inconclusive probe without starting the server.
func (n *Server) Status(ctx context.Context, hosts *host.Registry, params json.RawMessage) serverStatus {
	running, known := Running(ctx, hosts)
	installing, installErr := n.herdrInstalling() // herdrinstall.go
	out := serverStatus{Running: running, Known: known, Installing: installing, InstallError: installErr}
	var q struct {
		CheckStart bool `json:"check_start"`
	}
	if json.Unmarshal(params, &q) == nil && q.CheckStart && known {
		out.StartBlocked = proto.Bool(!running && !installing && n.herdrStartBlocked(ctx, hosts))
	}
	return out
}

// NoteRecycle records the time of an already completed server recovery.
func (n *Server) NoteRecycle(at time.Time) {
	n.starter.Lock()
	defer n.starter.Unlock()
	n.starter.MarkRecycle(at)
}
