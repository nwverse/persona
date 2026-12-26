//go:build !linux

package hostproc

// SetPIDNSReadersForTest is a no-op off Linux.
func SetPIDNSReadersForTest(func() string, func(int) string, func(int) []int) func() {
	return func() {}
}

// ParseStatusNSpid returns nil off Linux.
func ParseStatusNSpid([]byte) []int { return nil }

// ProcInnerNSPID returns 0 off Linux.
func ProcInnerNSPID(int) int { return 0 }

// ProcPIDNSOf returns "" off Linux.
func ProcPIDNSOf(int) string { return "" }

// ClassifyPeerPIDNS reports the same-namespace state off Linux.
func ClassifyPeerPIDNS(int) (PIDNSState, string) { return pidNSSame, "" }

// TranslateNSPID returns nsPID unchanged off Linux.
func TranslateNSPID(nsPID int, _ string, _ func(int, string) bool, _ func() map[int]bool, _ func(int) string) int {
	return nsPID
}

// TranslatePeerPID returns reportedPID and reportedStart unchanged off Linux.
func TranslatePeerPID(_ int, reportedPID int, reportedStart string, _ func(int, string) bool, _ func() map[int]bool, _ func(int) string) (int, string) {
	return reportedPID, reportedStart
}

// TranslatePIDs returns pids unchanged off Linux.
func TranslatePIDs(_ int, pids []int, _ func(int, string) bool, _ func() map[int]bool, _ func(int) string) []int {
	return pids
}

// TranslatePIDChecked returns (pid, true) for positive pids off Linux.
func TranslatePIDChecked(_ int, pid int, _ func(int, string) bool, _ func() map[int]bool, _ func(int) string) (int, bool) {
	if pid <= 0 {
		return 0, false
	}
	return pid, true
}
