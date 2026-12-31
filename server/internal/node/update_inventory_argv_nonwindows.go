//go:build !windows

package node

import "github.com/nwverse/persona/server/internal/node/machineops/doctor"

func updateProcessArgv(pid int) ([]string, error) {
	return doctor.ProcessArgv(pid)
}
