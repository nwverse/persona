package proc

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A shared RPC peer has no authenticated parent call on reverse requests.
// Give a preview its own transport, with no normal initialization, HTTP token,
// event handlers, or persistent data directory. Keep the sandbox and limits.
func previewSpec(base host.Spec, contribution, dir string) (host.Spec, error) {
	if !base.RPC || base.Command == "" || base.Attached || base.RPCSocket != "" || base.Handle == nil || base.Prepare != nil || base.Wrap != nil && base.PreviewWrap == nil {
		return host.Spec{}, &rpc.Error{Code: extension.CodePermissionDenied, Message: "isolated preview unavailable"}
	}
	var wrap func(string, []string) (string, []string, []string, error)
	if base.PreviewWrap != nil {
		wrap = func(cmd string, args []string) (string, []string, []string, error) {
			return base.PreviewWrap(dir, cmd, args)
		}
	}
	return host.Spec{
		ID: base.ID, Name: base.Name, Command: base.Command, Args: base.Args, Dir: base.Dir,
		Env:      []string{"HOME=" + dir, "PERSONA_PLUGIN_ID=" + base.ID, "PERSONA_PLUGIN_DIR=" + base.Dir, "PERSONA_PLUGIN_DATA=" + dir},
		CleanEnv: true, Resources: base.Resources, Wrap: wrap, OOMScoreAdj: base.OOMScoreAdj,
		RPC: true, RPCBounds: base.RPCBounds, OnCall: true, CallTimeout: base.CallTimeout,
		Check: base.Check, Moved: base.Moved, PrivateOutput: true,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Extension: extension.ExtensionInfo{ID: base.ID, Dir: base.Dir, DataDir: dir},
				Hub:       extension.HubInfo{ExtensionPoints: extension.PointVersions()},
				Active:    map[string][]string{"connectors": {contribution}},
			}, nil
		},
		Handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return base.Handle(connector.WithDryRunOnly(ctx), method, params)
		},
	}, nil
}

func (l Link) preview(ctx context.Context, method string, in, out any) error {
	dir, err := os.MkdirTemp("", "connector-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	spec, err := previewSpec(l.Proc.Spec(), l.ID, dir)
	if err != nil {
		return err
	}
	isolated := host.Start(ctx, spec)
	defer isolated.Stop()
	return isolated.Call(ctx, method, in, out)
}
