//go:build !linux && !darwin

package hostproc

import "errors"

// ReadProcArgv has no procfs to walk off Linux and macOS.
func ReadProcArgv(string, uint32) map[int][]string { return nil }

// ReadProcArgvChecked reports neither a process table nor completeness off Linux and macOS.
func ReadProcArgvChecked(string, uint32) (map[int][]string, bool) { return nil, false }

// ReadProcEnviron is unsupported off Linux and macOS.
func ReadProcEnviron(int) (string, error) { return "", errors.New("no process environments here") }
