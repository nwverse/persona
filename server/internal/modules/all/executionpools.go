//go:build !persona_without_execution_pools && !persona_core_only

package all

import executionpools "github.com/nwverse/persona/server/internal/modules/execution-pools"

// The execution pools module: opt-in (modapi.OptInModules); the assistant serves pools only while it is loaded.
func init() { modules = append(modules, executionpools.Module{}) }
