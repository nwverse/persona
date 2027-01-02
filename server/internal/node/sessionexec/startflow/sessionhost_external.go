package startflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// externalRuntimePrefix starts the runtime of a runner-hosted external adapter: external:<adapter id>.
const externalRuntimePrefix = "external:"

// Adapter state schemas; each is frozen like persona.handover/v2: later versions only add optional fields.
const (
	externalAdapterStateSchema = "persona.external-adapter/v1"
)

// ExternalRuntime is the runtime of a runner hosting adapter's conversations.
func ExternalRuntime(adapter string) string { return externalRuntimePrefix + adapter }

// externalAdapterState is a runner-hosted external adapter conversation's adapter state: the adapter protocol it
// speaks, the target it runs and that target's revision when it started, and the conversation's handover record
// (the runner record, as for Claude: the adapter speaks Claude's stream-json).
type externalAdapterState struct {
	Schema   string          `json:"schema"`
	Protocol int             `json:"protocol"`
	Adapter  string          `json:"adapter_id"`
	Target   string          `json:"target_id"`
	Revision string          `json:"revision"`
	Record   json.RawMessage `json:"record"`
}

// externalAdapterTarget is what an external adapter conversation was started on (externalAdapterState without the
// record).
type externalAdapterTarget struct {
	protocol                  int
	adapter, target, revision string
}

// externalTargets are the external adapter conversations this process runs in runners, by conversation.
var externalTargets sync.Map // string -> externalAdapterTarget

func encodeExternalAdapterState(t externalAdapterTarget, record []byte) ([]byte, error) {
	return json.Marshal(externalAdapterState{Schema: externalAdapterStateSchema, Protocol: t.protocol, Adapter: t.adapter,
		Target: t.target, Revision: t.revision, Record: record})
}

// decodeExternalAdapterState reads the state of an external adapter conversation and checks that this image can speak
// to it: the same adapter protocol, and a record bound to the launcher identity its adapter and target reserve.
func decodeExternalAdapterState[R interface{ HostedLauncher() string }](blob []byte) (externalAdapterTarget, []byte, error) {
	var s externalAdapterState
	if err := json.Unmarshal(blob, &s); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state: %w", err)
	}
	if s.Schema != externalAdapterStateSchema {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state schema %q", s.Schema)
	}
	if s.Protocol != proto.ExternalAdapterProtocol {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter protocol %d, this node speaks %d", s.Protocol, proto.ExternalAdapterProtocol)
	}
	if s.Adapter == "" || s.Target == "" {
		return externalAdapterTarget{}, nil, errors.New("external adapter state names no target")
	}
	var rec R
	if err := json.Unmarshal(s.Record, &rec); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter record: %w", err)
	}
	if rec.HostedLauncher() != proto.ExternalLauncherName(s.Adapter, s.Target) {
		return externalAdapterTarget{}, nil, errors.New("external adapter record names another launcher")
	}
	return externalAdapterTarget{protocol: s.Protocol, adapter: s.Adapter, target: s.Target, revision: s.Revision}, s.Record, nil
}

// ExternalHosting is a start of an external adapter in the stdio session host: the runner the caller prepared, as for
// every runner-hosted conversation, runs it, so the adapter outlives this node process and a hot exit hands it over like
// any runner (runtime external:<adapter id>, adapter state externalAdapterState). Until the conversation is live
// (finishExternalStartup), a cancelled startup kills it.
type AdapterCatalog interface {
	Lookup(string) (proto.ExternalLauncher, bool)
}
type ExternalRunner interface {
	Hosts(string)
	OnCleanup(func())
	Signal(bool) error
}
type ExternalHosting struct {
	target  externalAdapterTarget
	startup *ExternalStartup // nil: nobody can cancel it
}

func HostExternal(ctx context.Context, adapters AdapterCatalog, runner ExternalRunner, id, launcher string) (*ExternalHosting, error) {
	target, ok := adapters.Lookup(launcher)
	if !ok {
		return nil, sessionexec.Refusal("adapter_unavailable", i18n.T(i18n.From(ctx), "external-adapter.unavailable"), nil)
	}
	runner.Hosts(ExternalRuntime(target.AdapterID))
	runner.OnCleanup(func() { externalTargets.Delete(id) })
	return &ExternalHosting{externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: target.AdapterID,
		target: target.ID, revision: target.Revision}, ExternalStartupOf(ctx)}, ctx.Err()
}

func (h *ExternalHosting) Launched(id string, r ExternalRunner) {
	externalTargets.Store(id, h.target)
	if h.startup != nil {
		h.startup.Launched(func() { _ = r.Signal(true) })
	}
}

func IsExternal(runtime string) bool {
	id, ok := strings.CutPrefix(runtime, externalRuntimePrefix)
	return ok && id != ""
}
func ExternalTargetFor(id string) (externalAdapterTarget, bool) {
	v, ok := externalTargets.Load(id)
	if !ok {
		return externalAdapterTarget{}, false
	}
	return v.(externalAdapterTarget), true
}
func Target(protocol int, adapter, target, revision string) externalAdapterTarget {
	return externalAdapterTarget{protocol, adapter, target, revision}
}
func HandOffExternal[P interface{ ID() string }](dataDir string, p P, cursor uint64, handOff func(string, P, uint64) ([]byte, error)) ([]byte, error) {
	v, ok := externalTargets.Load(p.ID())
	if !ok {
		return nil, errors.New("no external adapter target recorded")
	}
	record, err := handOff(dataDir, p, cursor)
	if err != nil {
		return nil, err
	}
	return encodeExternalAdapterState(v.(externalAdapterTarget), record)
}

func RestoreExternal[R interface{ HostedLauncher() string }, P interface{ ID() string }](entry sessionhost.Hosted, restore func(sessionhost.Hosted) (P, error)) (P, error) {
	var zero P
	target, record, err := decodeExternalAdapterState[R](entry.AdapterBlob)
	if err != nil {
		return zero, err
	}
	if entry.Runtime != ExternalRuntime(target.adapter) {
		return zero, errors.New("external adapter state names another adapter")
	}
	inner := entry
	inner.AdapterBlob = record
	p, err := restore(inner)
	if err != nil {
		return zero, err
	}
	externalTargets.Store(p.ID(), target)
	return p, nil
}
