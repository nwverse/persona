// Package admissionpolicy holds the OS-aware default thresholds and resource-line evaluation rules
// for execution-Agent admission (server/internal/assistant/admission.go).
//
//persona:layer library
package admissionpolicy

import (
	"math"
	"strings"
)

const (
	// DefaultLoadPerCore refuses non-macOS starts when load1 exceeds cores times this (4 by default).
	DefaultLoadPerCore = 4.0
	// DefaultMaxSwapPercent is the swap line (#16757): a computer whose swap is at least this full while less than
	// 1/SwapFreeShare of its memory is available takes no new Agent.
	DefaultMaxSwapPercent = 80.0
	SwapFreeShare         = 4
	// DarwinSwapBudgetNum / DarwinSwapBudgetDen is the fraction of physical memory used as the swap reference ceiling
	// on macOS (2/5 = 40% of RAM, #18742).
	DarwinSwapBudgetNum = 2
	DarwinSwapBudgetDen = 5

	DefaultMinMemoryBytes       = int64(2) * 1024 * 1024 * 1024        // 2 GiB (non-macOS worker)
	DefaultHubMinMemoryBytes    = int64(2.5 * float64(1024*1024*1024)) // 2.5 GiB (non-macOS hub)
	DefaultDarwinMinMemoryBytes = int64(4) * 1024 * 1024 * 1024        // 4 GiB (macOS default, #22207)
)

// NormalizeOS returns a lowercase trimmed OS token ("darwin", "linux", "windows", or "").
func NormalizeOS(osName string) string {
	return strings.ToLower(strings.TrimSpace(osName))
}

// IsDarwin reports whether osName refers to macOS.
func IsDarwin(osName string) bool {
	return NormalizeOS(osName) == "darwin"
}

// EnforcesLoadGate reports whether the hard 1-minute load-per-core admission refusal applies on osName.
// macOS skips the hard 1-minute load refusal (#22207) because vm.loadavg spikes from background efficiency-core
// queues, indexing, and sleep/wake bursts even when CPU capacity and free memory are healthy; load per core remains
// a low-priority tie-breaker during automatic selection.
func EnforcesLoadGate(osName string) bool {
	return !IsDarwin(osName)
}

// ResolveMinMemoryBytes resolves the effective available-memory floor for one machine:
//   - per-machine override wins when positive;
//   - otherwise the hub machine uses hubMin when positive, falling back to 4 GiB on macOS or 2.5 GiB elsewhere;
//   - non-hub machines use globalMin when positive, falling back to 4 GiB on macOS or 2 GiB elsewhere.
func ResolveMinMemoryBytes(osName string, isHub bool, globalMin, hubMin, machineMin *int64) int64 {
	if machineMin != nil && *machineMin > 0 {
		return *machineMin
	}
	if isHub {
		if hubMin != nil && *hubMin > 0 {
			return *hubMin
		}
		if IsDarwin(osName) {
			return DefaultDarwinMinMemoryBytes
		}
		return DefaultHubMinMemoryBytes
	}
	if globalMin != nil && *globalMin > 0 {
		return *globalMin
	}
	if IsDarwin(osName) {
		return DefaultDarwinMinMemoryBytes
	}
	return DefaultMinMemoryBytes
}

// CheckSwap evaluates the swap admission line (#16757, #18742). Fixed-swap systems (Linux, Windows) compare
// swap_used against swap_total. On macOS, vm.swapusage reports dynamically allocated 1 GiB swapfiles whose total stays
// just above used, so swap_used is compared against maxSwap% of the RAM-based swap budget (2/5 of physical RAM, giving
// 32% of RAM at the default 80%). Both paths require available memory under a quarter of RAM and skip missing or
// out-of-range swap readings (swapTotal <= 0).
func CheckSwap(osName string, available, memTotal, swapUsed, swapTotal int64, maxSwap float64) (violated, darwin bool, limit int64) {
	if swapTotal <= 0 || available >= memTotal/SwapFreeShare {
		return false, false, 0
	}
	if IsDarwin(osName) {
		if float64(swapUsed)*100*DarwinSwapBudgetDen < maxSwap*DarwinSwapBudgetNum*float64(memTotal) {
			return false, false, 0
		}
		limit = int64(math.Round(float64(memTotal) * DarwinSwapBudgetNum * maxSwap / (100 * DarwinSwapBudgetDen)))
		return true, true, limit
	}
	if float64(swapUsed)*100 < maxSwap*float64(swapTotal) {
		return false, false, 0
	}
	return true, false, 0
}
