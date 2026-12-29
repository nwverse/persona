// Command cloud-devsky is Persona's provider of Devsky machines (docs/extensions/cloud-providers.md): one cloud_hosts
// contribution that lists the user's machines and releases one after a destructive confirmation, since at Devsky a
// stopped machine takes its disk with it. It starts nothing: Devsky's free machine may not start from a datacenter,
// VPN or proxy and Devsky does not say whose address it checks, so the offer points to Devsky's own site.
//
// The hub starts the program with no arguments and speaks the extension protocol to it. The API key comes from the
// hub's sealed secrets with initialize and stays in this process: nothing is written to disk, logged or answered.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"slices"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte

//go:embed cloud-provider.json
var profile []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (m struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic(err)
	}
	return m
}()

const (
	contribution = "devsky"
	secretKey    = "devsky_api_key"
)

// settings is the manifest's configuration as the hub sends it.
type settings struct{}

// baseURL points the adapter at a test server; empty in the program, where it uses the vendor's own address.
var baseURL string

func program() ext.Program {
	host := &cloudkit.Host{}
	return ext.Program{
		ID: about.ID, Version: about.Version, Manifest: manifest,
		Init: func(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			var cfg settings
			if err := in.Config(&cfg); err != nil {
				return nil, &ext.Error{Message: "the configuration could not be read"}
			}
			return host.Init(manifest, in, slices.Contains(in.Hub.Capabilities, wire.HubCapabilityCloudLifecycle), func(string) cloudkit.Built {
				key := in.Secrets[secretKey]
				if key == "" {
					return cloudkit.NotSetUp("the Devsky API key")
				}
				return cloudkit.Made(newAdapter(config{Keys: key, BaseURL: baseURL}))
			})
		},
		Namespaces: map[string]ext.Handler{ext.CloudNamespace: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			id := ext.Contribution(params)
			p := host.Provider(id)
			if p == nil {
				return nil, ext.NoContribution(id)
			}
			return ext.Methods{
				"instances": ext.Method(p.Instances),
				"instance":  ext.Method(p.Instance),
				"action":    ext.Method(p.Action),
				"snapshots": ext.Method(p.Snapshots),
				"offers":    ext.Method(p.Offers),
				"create":    ext.Method(p.Create),
				"deletion":  ext.Method(p.Deletion),
				"delete":    ext.Method(p.Delete),
			}.For(id)(ctx, method, params)
		}},
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		os.Stdout.Write(manifest)
		return
	}
	ext.Main(program())
}
