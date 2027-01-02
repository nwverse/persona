package secondopinionadapt

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errNodeCallUnavailable = errors.New("node call unavailable")

// PendingMachines reports computers waiting for owner trust confirmation (assistant.MachineTrust / devices.Devices).
type PendingMachines interface {
	PendingMachineIDs(context.Context) ([]string, error)
}

// NodeCall invokes one read-only RPC method on a computer's node (Service.call).
type NodeCall func(ctx context.Context, device, method string, params, out any) error

// Option configures direct construction-time collaborators and clock on Client.
type Option func(*Client)

type collaborators struct {
	settingsOf func() Settings
	modelsOf   func() *models.Component
	devicesOf  func() ports.Devices
	trustOf    func() PendingMachines
	nodeCall   NodeCall
	nowFn      func() time.Time
}

// WithCollaborators wires independent Core collaborators directly onto Client without routing them through Host.
// Every omitted or nil-returning collaborator fails closed without panicking:
//   - settings: nil or returning nil returns reviewUnavailable on every settings read/write;
//   - models: nil or returning nil reports unconfigured review.plan so reviews are refused;
//   - devices / trust: nil or returning nil leaves isolatedreview.Fleet nil so ViaMachine reviews fail closed;
//   - nodeCall: nil refuses git-identity and tracked-file reads with an error (reviewDenied).
func WithCollaborators(
	settings func() Settings,
	modelsOf func() *models.Component,
	devices func() ports.Devices,
	trust func() PendingMachines,
	nodeCall NodeCall,
) Option {
	return func(c *Client) {
		c.deps.settingsOf = settings
		c.deps.modelsOf = modelsOf
		c.deps.devicesOf = devices
		c.deps.trustOf = trust
		c.deps.nodeCall = nodeCall
	}
}

// WithClock overrides the clock used for quota buckets, cache TTLs, and work events.
// When omitted or returning the zero time, Client falls back to time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *Client) {
		c.deps.nowFn = now
	}
}

func (p *Client) reviewSettings() Settings {
	if p == nil || p.deps.settingsOf == nil {
		return nil
	}
	return p.deps.settingsOf()
}

func (p *Client) reviewModels() *models.Component {
	if p == nil || p.deps.modelsOf == nil {
		return nil
	}
	return p.deps.modelsOf()
}

func (p *Client) resolveReviewPlan(ctx context.Context) (assistantwire.ModelBinding, ai.Config, string, error) {
	m := p.reviewModels()
	if m == nil {
		return assistantwire.ModelBinding{}, ai.Config{}, "", reviewUnavailable
	}
	b, err := m.ResolveModel(ctx, models.PurposeReviewPlan)
	if err != nil || b.Provider == "" {
		return b, ai.Config{}, "", err
	}
	cfg, err := m.ApiConfig(ctx, b)
	return b, cfg, m.ModelBindingFingerprint(ctx, b), err
}

func (p *Client) fleet() isolatedreview.Fleet {
	if p == nil || p.deps.devicesOf == nil {
		return nil
	}
	var trust PendingMachines
	if p.deps.trustOf != nil {
		trust = p.deps.trustOf()
	}
	return ReviewFleet(p.deps.devicesOf(), trust)
}

func (p *Client) gitIdentity(ctx context.Context, machine wireids.MachineID, cwd string) (proto.RepositoryIdentity, error) {
	if p == nil || p.deps.nodeCall == nil {
		return proto.RepositoryIdentity{}, errNodeCallUnavailable
	}
	var out proto.RepositoryIdentity
	err := p.deps.nodeCall(ctx, string(machine), proto.MethodGitStatus, proto.GitIdentityParams{Cwd: cwd, IdentityOnly: true}, &out)
	return out, err
}

func (p *Client) readTrackedFiles(ctx context.Context, machine wireids.MachineID, params proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error) {
	if p == nil || p.deps.nodeCall == nil {
		return proto.WorktreeReadTrackedResult{}, errNodeCallUnavailable
	}
	var out proto.WorktreeReadTrackedResult
	err := p.deps.nodeCall(ctx, string(machine), proto.MethodWorktreeReadTracked, params, &out)
	return out, err
}
