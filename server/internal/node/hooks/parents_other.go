//go:build !windows

package hooks

import "github.com/nwverse/persona/server/internal/procinfo"

// ParentLookup uses the platform's direct parent query.
func ParentLookup(_ func(int) string, _ error) func(int) (int, error) { return procinfo.Parent }
