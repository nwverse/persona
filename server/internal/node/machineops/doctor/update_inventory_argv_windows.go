package doctor

import (
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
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
