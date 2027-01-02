package node

import (
	"encoding/binary"
	"errors"
	"os"
	"sync"
	"unsafe"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

// Codex on Windows has no ps, lsof or /proc to be found by (codex_discovery.go, codex_openfiles.go): its processes are
// read from the process table and their PEB (procs_windows.go), and what a process holds open from its own handle
// table. Nothing here starts a process; the scan runs every 30 seconds and again before a resume (CodexHeldNow).

// scanOpenRolloutsOS lists the rollouts each process has open: the disk files among its handles (duplicated into this
// process for a moment, nothing read from them) whose names are rollouts. ok is false when a process still running
// could not be read. A Codex has a few hundred handles; one process takes a few milliseconds. Asking each rollout who
// holds it (FileProcessIdsUsingFileInformation, the Restart Manager) took 40 ms per file, seconds for a home.
func scanOpenRolloutsOS(processes []codexdiscovery.Process) (map[int][]string, bool) {
	out := map[int][]string{}
	ok := true
	fileType := fileObjectType()
	for _, p := range processes {
		if p.PID <= 0 {
			continue
		}
		paths, err := openRolloutsOf(uint32(p.PID), fileType)
		if err != nil {
			if hostproc.HereProcessReadable(p.PID) {
				ok = false
			}
			continue
		}
		if len(paths) > 0 {
			out[p.PID] = paths
		}
	}
	return out, ok
}

// openRolloutsOf is the rollouts among the files the process pid has open. Only handles of fileType (the kernel's
// File objects; 0 when unknown: all) are looked at, and of those only disk files are asked their name: asking a pipe
// its name can hang behind a read waiting on it, asking its type does not.
func openRolloutsOf(pid uint32, fileType uint32) ([]string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_DUP_HANDLE, false, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	handles, err := processHandles(h)
	if err != nil {
		return nil, err
	}
	self := windows.CurrentProcess()
	var out []string
	for _, e := range handles {
		if fileType != 0 && e.objectType != fileType {
			continue
		}
		var dup windows.Handle
		if windows.DuplicateHandle(h, e.handle, self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS) != nil {
			continue
		}
		if t, err := windows.GetFileType(dup); err == nil && t == windows.FILE_TYPE_DISK {
			if p := localws.FinalPath(dup); codexhistory.RolloutIDPattern.MatchString(p) {
				out = append(out, p)
			}
		}
		windows.CloseHandle(dup)
	}
	return out, nil
}

// processHandle is one entry of a process's handle table (PROCESS_HANDLE_TABLE_ENTRY_INFO).
type processHandle struct {
	handle     windows.Handle
	objectType uint32
}

// processHandleEntry lays out PROCESS_HANDLE_TABLE_ENTRY_INFO for its offsets; entries are read as bytes.
type processHandleEntry struct {
	HandleValue      uintptr
	HandleCount      uintptr
	PointerCount     uintptr
	GrantedAccess    uint32
	ObjectTypeIndex  uint32
	HandleAttributes uint32
	Reserved         uint32
}

// maxHandleTable caps the handle table read from one process.
const maxHandleTable = 16 << 20

// processHandles lists the process's handles (ProcessHandleInformation: a count, a reserved word, then the entries).
func processHandles(h windows.Handle) ([]processHandle, error) {
	size := uint32(64 << 10)
	for {
		buf := make([]byte, size)
		var need uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessHandleInformation, unsafe.Pointer(&buf[0]), size, &need)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && size < maxHandleTable {
			size = min(max(need, size*2), maxHandleTable)
			continue
		}
		if err != nil {
			return nil, err
		}
		var e processHandleEntry
		word0 := unsafe.Sizeof(uintptr(0))
		step := unsafe.Sizeof(e)
		n := hostproc.WinWord(buf, 0)
		var out []processHandle
		for i := uintptr(0); i < n; i++ {
			at := 2*word0 + i*step
			if at+step > uintptr(len(buf)) {
				break
			}
			out = append(out, processHandle{
				handle:     windows.Handle(hostproc.WinWord(buf, at+unsafe.Offsetof(e.HandleValue))),
				objectType: binary.LittleEndian.Uint32(buf[at+unsafe.Offsetof(e.ObjectTypeIndex):]),
			})
		}
		return out, nil
	}
}

// fileObjectType is the kernel's object type number for File objects, from a handle of this process to NUL; 0 when it
// cannot be told (then every handle is looked at).
var fileObjectType = sync.OnceValue(func() uint32 {
	f, err := os.Open(os.DevNull)
	if err != nil {
		return 0
	}
	defer f.Close()
	handles, err := processHandles(windows.CurrentProcess())
	if err != nil {
		return 0
	}
	for _, e := range handles {
		if uintptr(e.handle) == f.Fd() {
			return e.objectType
		}
	}
	return 0
})
