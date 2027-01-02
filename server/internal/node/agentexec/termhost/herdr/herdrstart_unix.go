//go:build !windows

package herdr

import (
	"sync"
)

// PaneShell caches the original account shell inherited by Herdr.
var PaneShell = sync.OnceValue(UserShell)

// RestoreShells names the shells reading resume_argv after Herdr restarts.
var RestoreShells = func(string) []string { return []string{PaneShell()} }
