package agymodels

import (
	"context"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/proto"
)

// Facts is what the node composition root resolved for one request. Its fields stay private: the root builds one
// through the With... options and the execution package reads them. The only function value is the lazy login-shell
// path lookup used to fingerprint a shell launcher's binary.
type Facts struct {
	home            string
	dataRoot        string
	builtinBin      string
	launcherCommand string
	shell           string
	shellFlag       string
	channel         channelFacts
	remoteAgentOnly bool
	binary          func(context.Context, bool, string) (string, error)
	warmProxy       *sourceproxy.Lazy
}

type channelFacts struct {
	launcher   proto.ManagedLauncher
	env        []string
	provider   string
	registered bool
	ready      bool
}

// FactOption fills one resolved fact.
type FactOption func(*Facts)

// WithLocations sets the node home and default Antigravity data root.
func WithLocations(home, dataRoot string) FactOption {
	return func(f *Facts) { f.home, f.dataRoot = home, dataRoot }
}

// WithBuiltinExecutable sets the verified built-in companion path (or the installed CLI fallback).
func WithBuiltinExecutable(bin string) FactOption {
	return func(f *Facts) { f.builtinBin = bin }
}

// WithLauncherCommand sets the shell command for a non-managed launcher.
func WithLauncherCommand(command string) FactOption {
	return func(f *Facts) { f.launcherCommand = command }
}

// WithChannel sets the managed launcher resolution.
func WithChannel(l proto.ManagedLauncher, env []string, provider string, registered, ready bool) FactOption {
	return func(f *Facts) {
		f.channel = channelFacts{launcher: l, env: env, provider: provider, registered: registered, ready: ready}
	}
}

// WithRemoteAgentOnly records that a one-shot request cannot use this remote-agent launcher.
func WithRemoteAgentOnly(only bool) FactOption {
	return func(f *Facts) { f.remoteAgentOnly = only }
}

// WithWarmProxy sets the lazy attribution proxy for a managed warm channel.
func WithWarmProxy(proxy *sourceproxy.Lazy) FactOption {
	return func(f *Facts) { f.warmProxy = proxy }
}

// WithShell sets the login shell and its flag for shell-launched requests.
func WithShell(program, flag string) FactOption {
	return func(f *Facts) { f.shell, f.shellFlag = program, flag }
}

// WithBinary supplies the one lazy binary lookup the warm path needs: managed selects the direct agy executable;
// otherwise launcher is a shell command whose binary the login shell resolves. It is the only function value in Facts.
func WithBinary(lookup func(context.Context, bool, string) (string, error)) FactOption {
	return func(f *Facts) { f.binary = lookup }
}

// NewFacts assembles one request's resolved facts.
func NewFacts(opts ...FactOption) Facts {
	var f Facts
	for _, opt := range opts {
		opt(&f)
	}
	return f
}
