//go:build darwin

package doctor

import (
	"context"
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/procinfo"
)

func ownerProcessArgv(_ context.Context, readArgv func(int) ([]string, error)) (map[int][]string, error) {
	argvByPID, complete := procinfo.UserArgv(uint32(os.Getuid()), readArgv)
	if !complete || argvByPID == nil {
		return nil, fmt.Errorf("complete owner process inventory unavailable")
	}
	return argvByPID, nil
}
