//go:build !linux

package portscan

import "errors"

// procfsProcs is Linux's process listing (procfs_linux.go); macOS runs ps/sysctl, Windows takes a
// Toolhelp snapshot.
func procfsProcs(string) (map[int]Proc, error) {
	return nil, errors.New("no /proc process table here")
}
