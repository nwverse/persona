//go:build !darwin

package portscan

import "errors"

// sysctlProcs is macOS's process listing (sysctl_darwin.go); Linux reads /proc, Windows takes a
// Toolhelp snapshot.
func sysctlProcs(ArgvReader) (map[int]Proc, error) {
	return nil, errors.New("no kern.proc process table here")
}
