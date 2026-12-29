package cloudkit

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Host is what a provider's program keeps between the hub's initialize and its cloud.* calls: one Provider per
// cloud_hosts contribution of its manifest. A program with one vendor has one; cloud-hosts has many.
type Host struct {
	mu        sync.RWMutex
	providers map[string]*Provider
}

// Built is one contribution's adapter and whether the user set it up (credentials or hosts are there, usable or not).
type Built struct {
	Adapter    Adapter
	Configured bool
}

// Declared are a manifest's cloud_hosts contributions: their ids in order, and each one's custom actions with their
// safety levels. The manifest is the one place they are written.
func Declared(manifest []byte) (ids []string, custom map[string]map[wire.CloudCustomActionID]wire.CloudSafety, err error) {
	var m struct {
		Contributes struct {
			CloudHosts []wire.CloudHostItem `json:"cloud_hosts"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, nil, err
	}
	custom = map[string]map[wire.CloudCustomActionID]wire.CloudSafety{}
	for _, c := range m.Contributes.CloudHosts {
		id := string(c.ID)
		ids = append(ids, id)
		custom[id] = map[wire.CloudCustomActionID]wire.CloudSafety{}
		for _, a := range c.CustomActions {
			custom[id][a.ID] = a.Safety
		}
	}
	return ids, custom, nil
}

// Init builds the providers of manifest from what build makes of the hub's initialize, and answers which
// contributions this run has: the ones the user set up. The others stay registered and answer not_signed_in with what
// is missing, for a hub that asks anyway. Every secret the hub sent is removed from whatever the providers answer.
// lifecycle says the hub has the cloud_lifecycle capability (wire.HubCapabilityCloudLifecycle in in.Hub.Capabilities):
// only such a hub is sent what running an instance costs (CloudInstance.billing).
func (h *Host) Init(manifest []byte, in *ext.Init, lifecycle bool, build func(id string) Built) (map[string]any, error) {
	ids, custom, err := Declared(manifest)
	if err != nil {
		return nil, &ext.Error{Message: "the manifest could not be read"}
	}
	redactor := &Redactor{}
	for _, v := range in.Secrets {
		redactor.Add(v)
	}
	providers := map[string]*Provider{}
	active := []map[string]string{}
	for _, id := range ids {
		b := build(id)
		if b.Adapter == nil {
			b.Adapter = Missing(NotSignedIn("This provider is not part of this version."))
		}
		providers[id] = NewProvider(b.Adapter, Options{ID: id, Custom: custom[id], Redactor: redactor, StateDir: in.Info().DataDir, Billing: lifecycle})
		if b.Configured {
			active = append(active, map[string]string{"id": id})
		}
	}
	h.mu.Lock()
	h.providers = providers
	h.mu.Unlock()
	return map[string]any{"cloud_hosts": active}, nil
}

// Provider is the provider of a contribution, nil when the manifest has none or initialize has not come yet.
func (h *Host) Provider(id string) *Provider {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.providers[id]
}

// missing is the adapter of a provider that cannot work: every call answers why.
type missing struct{ err *Error }

// Missing is an adapter whose every call answers err: a provider the user gave nothing for, or whose credentials
// cannot be read.
func Missing(err *Error) Adapter { return missing{err} }

// NotSetUp is the result for a provider the user gave nothing for; what names it ("the API token").
func NotSetUp(what string) Built {
	return Built{Adapter: Missing(NotSignedIn("Not set up: add %s in this extension's settings.", what))}
}

// Made is the result of an adapter's constructor for a provider the user did set up: a constructor that refuses
// (credentials it cannot read) leaves a provider that says so.
func Made(adapter Adapter, err error) Built {
	if err != nil {
		return Built{Adapter: Missing(AsError(err)), Configured: true}
	}
	return Built{Adapter: adapter, Configured: true}
}

func (m missing) Instances(context.Context) ([]wire.CloudInstance, []string, error) {
	return nil, nil, m.err
}
func (m missing) Instance(context.Context, wire.CloudInstanceRef) (wire.CloudInstance, error) {
	return wire.CloudInstance{}, m.err
}
func (m missing) Action(context.Context, Action) (wire.CloudActionResult, error) {
	return wire.CloudActionResult{}, m.err
}
func (m missing) Snapshots(context.Context, wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, m.err
}
