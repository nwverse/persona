// Package secretfill is filling secrets into a page in the browser or into an app (docs/extensions/secret-providers.md
// "Filling a page in the browser", #20352): the extensions' browser_run and computer_run read the references, check
// each item against the page or the app and ask here whether the computer can take a fill and who approves it
// (extmgr's Options.SecretFillReady and ApproveSecretFill, which the manager wires to the root's secret_fill.go). It
// also says why a computer's node cannot take a secret, for a fill and for an Agent's hand-off, and what machines_list
// shows of it. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through its
// exported names.
//
//persona:layer application
package secretfill

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

var errApprovalUnavailable = errors.New("secret fill approval card unavailable")

// Host is what a fill takes from the rest of the assistant beyond its construction-time collaborators: the platform's
// base (the hub's hello, a computer as the hub lists it, the user's language and the log)
// (docs/server/architecture.md "The assistant root package"). The root Service satisfies it directly.
type Host interface {
	platform.Base
}

// Nodes is the devices' word on what a computer's node announced (the root's nodeAnnouncer).
type Nodes interface {
	NodeAnnounced(id, capability string) bool
}

// Secrets is what a fill asks of the provider extensions (extmgr.Manager): the provider of an item, whether Always
// rules cover filling it into a site on a computer, and keeping new ones.
type Secrets interface {
	SecretProviderOf(reference string) (extension.SecretProvider, bool)
	FillRuleCovers(ctx context.Context, item, site, machine string) bool
	AddHandoffRules(ctx context.Context, rules []extmgr.HandoffRule) error
}

var _ Secrets = (*extmgr.Manager)(nil)

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// Component is the fill. It holds no state of its own, so the root makes one on each use.
type Component struct {
	host Host

	physicalNodesFn    func() Nodes
	knowsMachineFn     func(machine string) bool
	fillSecretsFn      func() Secrets
	handoffUserTurnFn  func(ctx context.Context, machine, self string) bool
	askSecretFormFn    func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	takeHandoffClaimFn func(id string) (deviceID string, always, ok bool)
	takeHandoffPushFn  func(id string) (expired func(waited time.Duration) string)
	ownerCardMaxWaitFn func() time.Duration
	handoffCardWaitFn  func() time.Duration
}

// New is the fill on h with optional construction-time collaborators. Any omitted or nil collaborator fails closed.
func New(h Host, opts ...Option) *Component {
	if isNilValue(h) {
		h = nil
	}
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// WithNodes wires the physical node capability lookup and machine-ownership check.
// When omitted or nil, physicalNodes returns nil and knowsMachine returns false (refusing secret fill).
func WithNodes(physicalNodes func() Nodes, knowsMachine func(machine string) bool) Option {
	return func(c *Component) {
		c.physicalNodesFn = physicalNodes
		c.knowsMachineFn = knowsMachine
	}
}

// WithSecrets wires the secret-provider collaborator lookup.
// When omitted or nil (or returning nil / typed-nil), fillSecrets returns nil so Approve refuses as unavailable.
func WithSecrets(fn func() Secrets) Option {
	return func(c *Component) {
		c.fillSecretsFn = fn
	}
}

// WithApproval wires the hand-off approval collaborators:
//   - handoffUserTurn: whether the last turn was sent by the user (nil fails closed to false, never bypassing cards);
//   - askSecretForm: posts the secret fill card and waits for resolution (nil returns errApprovalUnavailable);
//   - takeClaim: consumes the hub-vouched approval claim (nil returns "", false, false so unvouched replies are refused);
//   - takePush: consumes the push outcome formatter (nil or returning nil falls back to a safe default expiry message).
func WithApproval(
	handoffUserTurn func(ctx context.Context, machine, self string) bool,
	askSecretForm func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error),
	takeClaim func(id string) (deviceID string, always, ok bool),
	takePush func(id string) (expired func(waited time.Duration) string),
) Option {
	return func(c *Component) {
		c.handoffUserTurnFn = handoffUserTurn
		c.askSecretFormFn = askSecretForm
		c.takeHandoffClaimFn = takeClaim
		c.takeHandoffPushFn = takePush
	}
}

// WithCardWaits wires lazy readers for the unseen-card cap and seen-card TTL.
// Readers are evaluated on each Approve call so mutable package-level waits updated in tests take effect live.
// When omitted, nil, or returning <= 0, each wait resolves to 0 (immediately expired / zero seen TTL).
func WithCardWaits(ownerMaxWait, handoffWait func() time.Duration) Option {
	return func(c *Component) {
		c.ownerCardMaxWaitFn = ownerMaxWait
		c.handoffCardWaitFn = handoffWait
	}
}

func (c *Component) physicalNodes() Nodes {
	if c == nil || c.physicalNodesFn == nil {
		return nil
	}
	nodes := c.physicalNodesFn()
	if isNilValue(nodes) {
		return nil
	}
	return nodes
}

func (c *Component) knowsMachine(machine string) bool {
	if c == nil || c.knowsMachineFn == nil {
		return false
	}
	return c.knowsMachineFn(machine)
}

func (c *Component) fillSecrets() Secrets {
	if c == nil || c.fillSecretsFn == nil {
		return nil
	}
	s := c.fillSecretsFn()
	if isNilValue(s) {
		return nil
	}
	return s
}

func (c *Component) handoffUserTurn(ctx context.Context, machine, self string) bool {
	if c == nil || c.handoffUserTurnFn == nil {
		return false
	}
	return c.handoffUserTurnFn(ctx, machine, self)
}

func (c *Component) askSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if c == nil || c.askSecretFormFn == nil {
		return proto.Resolution{}, errApprovalUnavailable
	}
	return c.askSecretFormFn(ctx, ix)
}

func (c *Component) takeHandoffClaim(id string) (deviceID string, always, ok bool) {
	if c == nil || c.takeHandoffClaimFn == nil {
		return "", false, false
	}
	return c.takeHandoffClaimFn(id)
}

func (c *Component) takeHandoffPush(id string) func(waited time.Duration) string {
	if c == nil || c.takeHandoffPushFn == nil {
		return defaultExpiredMessage
	}
	if fn := c.takeHandoffPushFn(id); fn != nil {
		return fn
	}
	return defaultExpiredMessage
}

func (c *Component) ownerCardMaxWait() time.Duration {
	if c == nil || c.ownerCardMaxWaitFn == nil {
		return 0
	}
	if d := c.ownerCardMaxWaitFn(); d > 0 {
		return d
	}
	return 0
}

func (c *Component) handoffCardWait() time.Duration {
	if c == nil || c.handoffCardWaitFn == nil {
		return 0
	}
	if d := c.handoffCardWaitFn(); d > 0 {
		return d
	}
	return 0
}

func defaultExpiredMessage(time.Duration) string {
	return "The hand-off card expired unanswered. The user did not respond on iPhone or the web before it expired."
}

func nodeAnnounced(nodes Nodes, id, capability string) bool {
	if isNilValue(nodes) {
		return false
	}
	return nodes.NodeAnnounced(id, capability)
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
