package doctor

import "golang.org/x/sys/unix"

// ProcessArgv reads pid's kernel argv via KERN_PROCARGS2.
func ProcessArgv(pid int) ([]string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	return ParseDarwinArgv(data)
}
