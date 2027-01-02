package update

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the connection-scoped node state the update flow reads or writes.
// The root package owns these operations; the update package owns the command
// ordering and its admission/preflight state.
type Host interface {
	MachineUID() string
	VerifySwitchIdle(ctx context.Context) bool
	AnnouncesHotUpdate() bool
	RecordCommit(id, target string) error
	Confirmable(version string) error
	Confirmed(version string)
}

// GraceSetter applies the handoff grace of the resident reload drain.
type GraceSetter interface {
	SetGrace(grace time.Duration)
}

// Service owns the node.update.* command flow for one connection generation.
// The manager is the process-long updater shared by every connection, nil on a
// stdio node; the admission is this connection's own. The nil Service is a node
// built without one: it takes no update, so it
// has no grace to set and nothing holds its work back.
type Service struct {
	manager   *nodeupdate.Manager
	bundle    nodeupdate.AppBundle
	admission Admission
	host      Host
	grace     GraceSetter
	logf      func(string, ...any)
}

// NewService binds the connection-scoped host and logger to the update manager
// and the bundle the node's program runs from.
func NewService(host Host, manager *nodeupdate.Manager, bundle nodeupdate.AppBundle, logf func(string, ...any)) *Service {
	return &Service{host: host, manager: manager, bundle: bundle, logf: logf}
}

// SetGraceSetter binds the resident reload's grace control.
func (s *Service) SetGraceSetter(grace GraceSetter) {
	if s != nil {
		s.grace = grace
	}
}

// Capability says whether the node takes a node update, and why not.
func (s *Service) Capability() (bool, string) {
	if s == nil {
		return (*nodeupdate.Manager)(nil).Capability()
	}
	return s.manager.Capability()
}

// ManagedBy is what updates the node instead, "" when nothing does.
func (s *Service) ManagedBy() proto.UpdateManagedBy {
	if s == nil {
		return ""
	}
	return s.bundle.ManagedBy()
}

// AnnouncedCapabilities appends the updater's dynamic optional capabilities (such as
// mac_bundle_update_v1 and opt-in node_update_local_mirror_v1) to capabilities.
func (s *Service) AnnouncedCapabilities(capabilities []string) []string {
	if s.ManagedBy() == proto.UpdateManagedByPersonaLinkApp {
		capabilities = append(capabilities, nodeproto.MacBundleUpdate)
	}
	return nodeproto.WithOptionalCapability(capabilities, nodeupdate.LocalMirrorEnabled(), nodeproto.NodeUpdateLocalMirror)
}

// LineWritten is the peer's callback that starts an accepted update once its
// reply has been written; nil on a node without an update manager.
func (s *Service) LineWritten() func([]byte) {
	if s == nil || s.manager == nil {
		return nil
	}
	return doctor.UpdateResponseWritten(s.manager.ResponseWritten)
}

// Enter admits a non-read-only RPC against the upgrade seal. The caller runs
// it before the method span and releases it when the call returns.
func (s *Service) Enter() (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	return s.admission.Enter()
}

// Handle answers one node.update.* method in the original order: idle proof,
// bundle trigger, then capability-gated update transactions.
func (s *Service) Handle(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if s != nil && method == nodeproto.MethodUpdateCheckIdle {
		return s.admission.Check(ctx, raw, s.host.MachineUID(), s.host.VerifySwitchIdle)
	}
	if s != nil && method == nodeproto.MethodUpdateTriggerBundle {
		return s.bundle.Trigger(ctx, raw)
	}
	if ok, reason := s.Capability(); !ok {
		return nil, fmt.Errorf("node update unavailable: %s", reason)
	}
	switch method {
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.manager.Begin(p)
	case "node.update.pull":
		var p proto.NodeUpdatePullParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.manager.Pull(ctx, p)
	case "node.update.chunk":
		// Bound the base64 payload before decoding an untrusted allocation.
		if len(raw) > 2*nodeupdate.MaxChunk+1024 {
			return nil, fmt.Errorf("node chunk exceeds limit")
		}
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.manager.Chunk(p)
	case "node.update.commit":
		var p proto.NodeUpdateCommitParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.HandoffGraceSeconds != nil && (*p.HandoffGraceSeconds < 0 || *p.HandoffGraceSeconds > proto.MaxNodeUpdateHandoffGraceSeconds) {
			return nil, fmt.Errorf("handoff_grace_seconds must be between 0 and %d", proto.MaxNodeUpdateHandoffGraceSeconds)
		}
		// Every session is held by a detached session host and handed over at the exit, so the commit never waits for
		// busy conversations or refuses with node_update_busy. The runner inventory transaction still binds the update
		// to its conversations for node.update.confirm accounting (runnerHandoverConfirmable).
		hot := s.host.AnnouncesHotUpdate()
		result, err := s.manager.Commit(ctx, p.ID, nil)
		if err == nil && hot {
			if err := s.host.RecordCommit(p.ID, s.manager.PendingTarget(p.ID)); err != nil {
				s.logf("node update: runner inventory for %s: %v", p.ID, err)
			}
		}
		if err == nil && p.HandoffGraceSeconds != nil {
			s.grace.SetGrace(time.Duration(*p.HandoffGraceSeconds) * time.Second)
		}
		return result, err
	case "node.update.abort":
		var p proto.NodeUpdateAbortParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, s.manager.Abort(p.ID)
	case "node.update.confirm":
		var p proto.NodeUpdateConfirmParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		// A hot update is confirmed only once every runner it counted is accounted for (runner_handover.go).
		if err := s.host.Confirmable(p.Version); err != nil {
			return nil, err
		}
		if err := s.manager.Confirm(p.Version); err != nil {
			return nil, err
		}
		s.host.Confirmed(p.Version)
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("unknown node update method %q", method)
	}
}
