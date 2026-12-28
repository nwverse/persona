//go:build linux

package hostproc

import (
	"bytes"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var (
	selfPIDNSOnce  sync.Once
	selfPIDNSValue string

	pidNSReadersMu sync.RWMutex
	readSelfPIDNS  = defaultReadSelfPIDNS
	readProcPIDNS  = defaultReadProcPIDNS
	readProcNSpids = defaultReadProcNSpids
)

// SetPIDNSReadersForTest overrides the Linux /proc PID-namespace readers and clears the translation
// cache; the returned callback restores the previous readers and clears the cache again.
func SetPIDNSReadersForTest(self func() string, procNS func(int) string, nsPIDs func(int) []int) func() {
	pidNSReadersMu.Lock()
	oldSelf, oldNS, oldPIDs := readSelfPIDNS, readProcPIDNS, readProcNSpids
	if self != nil {
		readSelfPIDNS = self
	}
	if procNS != nil {
		readProcPIDNS = procNS
	}
	if nsPIDs != nil {
		readProcNSpids = nsPIDs
	}
	pidNSReadersMu.Unlock()
	resetNSPIDCache()
	return func() {
		pidNSReadersMu.Lock()
		readSelfPIDNS, readProcPIDNS, readProcNSpids = oldSelf, oldNS, oldPIDs
		pidNSReadersMu.Unlock()
		resetNSPIDCache()
	}
}

func currentPIDNSReaders() (func() string, func(int) string, func(int) []int) {
	pidNSReadersMu.RLock()
	self, procNS, nsPIDs := readSelfPIDNS, readProcPIDNS, readProcNSpids
	pidNSReadersMu.RUnlock()
	return self, procNS, nsPIDs
}

func defaultReadSelfPIDNS() string {
	selfPIDNSOnce.Do(func() {
		if target, err := os.Readlink("/proc/self/ns/pid"); err == nil {
			selfPIDNSValue = target
		}
	})
	return selfPIDNSValue
}

func defaultReadProcPIDNS(pid int) string {
	if pid <= 0 {
		return ""
	}
	target, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/pid")
	if err != nil {
		return ""
	}
	return target
}

// ProcPIDNSOf returns the Linux PID namespace identifier of pid, or "" when unreadable.
func ProcPIDNSOf(pid int) string {
	_, procNS, _ := currentPIDNSReaders()
	return procNS(pid)
}

func defaultReadProcNSpids(pid int) []int {
	if pid <= 0 {
		return nil
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return nil
	}
	return ParseStatusNSpid(b)
}

// ParseStatusNSpid extracts the integer PIDs from the "NSpid:" line of Linux /proc/<pid>/status.
// For a process inside a child PID namespace, Linux reports outermost (host) PID first and
// innermost (container) PID last, e.g. "NSpid:\t3981990\t1802499".
func ParseStatusNSpid(data []byte) []int {
	const prefix = "NSpid:"
	for len(data) > 0 {
		var line []byte
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			line, data = data[:idx], data[idx+1:]
		} else {
			line, data = data, nil
		}
		if !bytes.HasPrefix(line, []byte(prefix)) {
			continue
		}
		fields := strings.Fields(string(line[len(prefix):]))
		if len(fields) == 0 {
			return nil
		}
		out := make([]int, 0, len(fields))
		for _, f := range fields {
			v, err := strconv.Atoi(f)
			if err != nil || v <= 0 {
				return nil
			}
			out = append(out, v)
		}
		return out
	}
	return nil
}

// ProcInnerNSPID returns hostPID's innermost container-namespace PID when hostPID runs in a child
// PID namespace of this node, or 0 when it shares this node's PID namespace (or cannot be inspected).
func ProcInnerNSPID(hostPID int) int {
	if hostPID <= 0 {
		return 0
	}
	_, _, nsPIDs := currentPIDNSReaders()
	nspids := nsPIDs(hostPID)
	if len(nspids) < 2 {
		return 0
	}
	inner := nspids[len(nspids)-1]
	if inner <= 0 || inner == hostPID {
		return 0
	}
	return inner
}

// ClassifyPeerPIDNS reports whether peerHostPID shares this node's PID namespace (PIDNSSame),
// runs in a different inspectable PID namespace (PIDNSForeign with ns), or could not be verified
// (PIDNSUnknown).
func ClassifyPeerPIDNS(peerHostPID int) (PIDNSState, string) {
	if peerHostPID <= 0 {
		return pidNSUnknown, ""
	}
	selfReader, procNS, _ := currentPIDNSReaders()
	selfNS := selfReader()
	peerNS := procNS(peerHostPID)
	if selfNS == "" || peerNS == "" {
		return pidNSUnknown, ""
	}
	if peerNS == selfNS {
		return pidNSSame, ""
	}
	return pidNSForeign, peerNS
}

type nsPIDKey struct {
	ns  string
	pid int
}

type nsPIDEntry struct {
	hostPID int
	start   string
}

var nsPIDCache = struct {
	sync.Mutex
	m map[nsPIDKey]nsPIDEntry
}{m: map[nsPIDKey]nsPIDEntry{}}

// resetNSPIDCache clears the cached container-to-host PID translations.
func resetNSPIDCache() {
	nsPIDCache.Lock()
	nsPIDCache.m = map[nsPIDKey]nsPIDEntry{}
	nsPIDCache.Unlock()
}

// TranslateNSPID translates nsPID (a PID inside targetNS) to its host PID in this node's PID
// namespace by scanning /proc/<pid>/ns/pid and /proc/<pid>/status NSpid. Returns 0 when not found.
func TranslateNSPID(nsPID int, targetNS string, alive func(int, string) bool, running func() map[int]bool, startMark func(int) string) int {
	if nsPID <= 0 || targetNS == "" {
		return 0
	}
	selfReader, procNS, nsPIDs := currentPIDNSReaders()
	selfNS := selfReader()
	if selfNS != "" && targetNS == selfNS {
		return nsPID
	}
	key := nsPIDKey{ns: targetNS, pid: nsPID}
	nsPIDCache.Lock()
	cached, ok := nsPIDCache.m[key]
	nsPIDCache.Unlock()
	if ok && cached.hostPID > 0 && alive != nil && alive(cached.hostPID, cached.start) {
		if procNS(cached.hostPID) == targetNS {
			if nspids := nsPIDs(cached.hostPID); len(nspids) >= 2 && nspids[len(nspids)-1] == nsPID {
				return cached.hostPID
			}
		}
	}
	if running == nil {
		running = RunningPIDs
	}
	pids := running()
	if len(pids) == 0 {
		return 0
	}
	for hostPID := range pids {
		if hostPID <= 0 {
			continue
		}
		if procNS(hostPID) != targetNS {
			continue
		}
		nspids := nsPIDs(hostPID)
		if len(nspids) < 2 || nspids[len(nspids)-1] != nsPID {
			continue
		}
		start := ""
		if startMark != nil {
			start = startMark(hostPID)
		}
		nsPIDCache.Lock()
		if len(nsPIDCache.m) > 512 {
			nsPIDCache.m = map[nsPIDKey]nsPIDEntry{}
		}
		nsPIDCache.m[key] = nsPIDEntry{hostPID: hostPID, start: start}
		nsPIDCache.Unlock()
		return hostPID
	}
	return 0
}

// TranslatePeerPID translates a PID reported over a unix socket when the connected peer runs in a
// different PID namespace from this node. If the peer's PID namespace cannot be determined
// (PIDNSUnknown), returns (0, "") instead of treating the PID as a host PID.
func TranslatePeerPID(connPeerHostPID, reportedPID int, reportedStart string, alive func(int, string) bool, running func() map[int]bool, startMark func(int) string) (int, string) {
	if reportedPID <= 0 {
		return 0, ""
	}
	state, ns := ClassifyPeerPIDNS(connPeerHostPID)
	switch state {
	case pidNSSame:
		return reportedPID, reportedStart
	case pidNSForeign:
		hostPID := TranslateNSPID(reportedPID, ns, alive, running, startMark)
		if hostPID <= 0 {
			return 0, ""
		}
		// Translating the PID must not replace the reported process identity after PID reuse.
		return hostPID, reportedStart
	default:
		return 0, ""
	}
}

// TranslatePIDs translates container-namespace PIDs returned by a peer into host PIDs.
func TranslatePIDs(peerHostPID int, pids []int, alive func(int, string) bool, running func() map[int]bool, startMark func(int) string) []int {
	if len(pids) == 0 {
		return nil
	}
	state, ns := ClassifyPeerPIDNS(peerHostPID)
	switch state {
	case pidNSSame:
		return slices.Clone(pids)
	case pidNSForeign:
		out := make([]int, 0, len(pids))
		for _, p := range pids {
			if hostPID := TranslateNSPID(p, ns, alive, running, startMark); hostPID > 0 {
				out = append(out, hostPID)
			}
		}
		return out
	default:
		return nil
	}
}

// TranslatePIDChecked translates a single PID reported by a peer into a host PID.
func TranslatePIDChecked(peerHostPID, pid int, alive func(int, string) bool, running func() map[int]bool, startMark func(int) string) (int, bool) {
	if pid <= 0 {
		return 0, false
	}
	state, ns := ClassifyPeerPIDNS(peerHostPID)
	switch state {
	case pidNSSame:
		return pid, true
	case pidNSForeign:
		hostPID := TranslateNSPID(pid, ns, alive, running, startMark)
		return hostPID, hostPID > 0
	default:
		return 0, false
	}
}
