package webpublishadapt

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
)

var (
	errViewReaderUnavailable   = errors.New("web_publish: live view reader unavailable")
	errMachineTrustUnavailable = errors.New("web_publish: machine trust verifier unavailable")
	errNodeCallUnavailable     = errors.New("node call unavailable")
)

// ViewHTMLReader extracts the HTML body and title from a version-checked live view card (*views.Component).
type ViewHTMLReader interface {
	ReadViewHTML(ctx context.Context, machine, session, viewID string, version int64) (string, string, error)
}

// LogicalRootLookup resolves the physical device layer and logical conversation root machine (*logicalhistory.Component).
type LogicalRootLookup interface {
	PhysicalDevices() ports.Devices
	ReadRootMachine(machine, session string) (string, error)
}

// MachineTrustCheck verifies whether a computer is confirmed for web publishing (Service.machineTrust).
type MachineTrustCheck func(ctx context.Context, id string) error

// NodeCall invokes one node RPC method on a computer (Service.call).
type NodeCall func(ctx context.Context, device, method string, params, out any) error

// Option configures construction-time dependencies on a Port.
type Option func(*Port)

type collaborators struct {
	viewsOf      func() ViewHTMLReader
	devicesOf    func() ports.Devices
	logicalOf    func() LogicalRootLookup
	machineTrust MachineTrustCheck
	nodeCall     NodeCall
}

// WithCollaborators wires independent Core collaborators directly onto Port without routing them through Host.
// Every omitted, nil, or nil-returning collaborator fails closed without panicking:
//   - views: nil or returning nil refuses from_view reads with errViewReaderUnavailable;
//   - devices: nil or returning nil falls back to the raw trimmed machine ID for canonicalization;
//   - logical: nil or returning nil falls back to the caller machine for logical execution lookup (and leaves
//     physical device resolution unavailable unless WithPhysicalDevices is configured);
//   - machineTrust: nil refuses all caller and target machine trust checks fail-closed;
//   - nodeCall: nil refuses source_path node packing and chunk reads with errNodeCallUnavailable.
func WithCollaborators(
	views func() ViewHTMLReader,
	devices func() ports.Devices,
	logical func() LogicalRootLookup,
	machineTrust MachineTrustCheck,
	nodeCall NodeCall,
) Option {
	return func(p *Port) {
		p.deps = collaborators{
			viewsOf:      views,
			devicesOf:    devices,
			logicalOf:    logical,
			machineTrust: machineTrust,
			nodeCall:     nodeCall,
		}
	}
}

// WithAssistantID configures the manager identity provider (defaults to the built-in assistant).
func WithAssistantID(fn func() string) Option { return func(p *Port) { p.assistantID = fn } }

// WithHubClient configures the HubClient provider used for artifact bus RPCs.
func WithHubClient(fn func() HubClient) Option { return func(p *Port) { p.hubClient = fn } }

// WithPhysicalDevices configures the physical device resolver for explicit machine source_path targets.
func WithPhysicalDevices(fn func() filetransfer.Physical) Option {
	return func(p *Port) { p.physicalDevices = fn }
}

// WithClock configures the clock used for config cache TTL and confirmation card expiry.
func WithClock(now func() time.Time) Option { return func(p *Port) { p.clock = now } }

func (p *Port) canonicalMachine(machine string) string {
	if p != nil && p.deps.devicesOf != nil {
		if devs := p.deps.devicesOf(); devs != nil {
			if canon := strings.TrimSpace(devs.Canonical(machine)); canon != "" {
				return canon
			}
		}
	}
	return strings.TrimSpace(machine)
}

func (p *Port) executionMachine(ctx context.Context, machine, session string, assistant bool) string {
	if caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated); ok &&
		caller.Machine == machine && caller.Session == session && caller.Current() && caller.PhysicalMachine != "" {
		return caller.PhysicalMachine
	}
	if assistant && machine != "" && session != "" {
		root := machine
		if p != nil && p.deps.logicalOf != nil {
			if lh := p.deps.logicalOf(); lh != nil {
				if rm, _ := lh.ReadRootMachine(machine, session); rm != "" {
					root = rm
				}
			}
		}
		if p != nil && p.host != nil {
			if exec := convswitch.ExecutionMachine(ctx, p.host.Store(), root, session); exec != "" {
				return exec
			}
		}
	}
	return machine
}

func (p *Port) resolvePhysicalDevices() filetransfer.Physical {
	if p != nil && p.physicalDevices != nil {
		return p.physicalDevices()
	}
	if p != nil && p.deps.logicalOf != nil {
		if lh := p.deps.logicalOf(); lh != nil {
			if phys := lh.PhysicalDevices(); phys != nil {
				return phys
			}
		}
	}
	return nil
}

func (p *Port) checkMachineTrust(ctx context.Context, id string) error {
	if p == nil || p.deps.machineTrust == nil {
		return errMachineTrustUnavailable
	}
	return p.deps.machineTrust(ctx, id)
}

func (p *Port) readViewHTML(ctx context.Context, machine, session, viewID string, version int64) (string, string, error) {
	if p == nil || p.deps.viewsOf == nil {
		return "", "", errViewReaderUnavailable
	}
	v := p.deps.viewsOf()
	if v == nil {
		return "", "", errViewReaderUnavailable
	}
	return v.ReadViewHTML(ctx, machine, session, viewID, version)
}

func (p *Port) callNode(ctx context.Context, device, method string, params, out any) error {
	if p == nil || p.deps.nodeCall == nil {
		return errNodeCallUnavailable
	}
	return p.deps.nodeCall(ctx, device, method, params, out)
}
