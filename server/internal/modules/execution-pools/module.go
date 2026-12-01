// Package executionpools is the execution pools module (docs/assistant/execution-pools.md): named groups of launch
// candidates an Agent or a plan step may run in, for owners who want that control over the simple model setup. It is
// opt-in (modapi.OptInModules): a hub runs without pools until the owner turns the module on. This package is what the
// manager's list (internal/modules/all) holds of it: its manifest, so the kernel announces module.execution-pools,
// and the assistant serves the pool routes, tool arguments and capabilities only while the module is loaded.
//
//persona:layer library
package executionpools

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the execution pools module's manager side.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("execution-pools: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing: the kernel announces the module's flag (module.execution-pools) and the assistant gates the
// pools on the module being loaded.
func (Module) Register(modapi.Host) error { return nil }
