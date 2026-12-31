package doctor

import (
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"golang.org/x/sys/windows"
)

// ProcessArgv is the command line in pid's PEB: the same authoritative one the process inventory's scan reads.
func ProcessArgv(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, errors.New("invalid process id")
	}
	p, err := hostproc.ReadWinProc(uint32(pid), nil)
	if err != nil {
		return nil, err
	}
	argv := p.Argv()
	if len(argv) == 0 {
		return nil, errors.New("incomplete process arguments")
	}
	return argv, nil
}

// ProcessExecPath is the executable the kernel ran for pid (QueryFullProcessImageName).
func ProcessExecPath(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("invalid process id")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n := uint32(len(buf))
		err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		if err == nil {
			return windows.UTF16ToString(buf[:n]), nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || len(buf) >= 1<<15 {
			return "", err
		}
		buf = make([]uint16, len(buf)*2)
	}
}
