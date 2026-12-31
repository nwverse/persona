package keepawake

import "syscall"

var procSetThreadExecutionState = syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")

// setExecutionState sets the calling thread's execution state; false: Windows refused.
var setExecutionState = func(flags uint32) bool {
	previous, _, _ := procSetThreadExecutionState.Call(uintptr(flags))
	return previous != 0
}
