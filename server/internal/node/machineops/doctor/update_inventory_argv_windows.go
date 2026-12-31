package doctor

import (
	"errors"

	"golang.org/x/sys/windows"
)

// ProcessArgv is supplied on Windows by the caller's PEB reader through
// UpdateProcessCensus; direct calls without that reader fail closed.
func ProcessArgv(int) ([]string, error) {
	return nil, errors.New("authoritative process arguments require Windows PEB reader")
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
