//go:build !windows

package keepawake

// setExecutionState is Windows only; tests replace it.
var setExecutionState = func(uint32) bool { return false }
