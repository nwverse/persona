package companions

import (
	"context"
	"log"
	"slices"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
)

type Config struct {
	dataDir, program, home, distro string
	dirs                           []string
	logger                         *log.Logger
}

func NewConfig(dataDir, program, home, distro string, dirs []string, logger *log.Logger) Config {
	return Config{dataDir, program, home, distro, slices.Clone(dirs), logger}
}

type Local interface {
	CompanionRun() Run
	CompanionHome() string
	Reserved(string) bool
	RememberAgyRoot(string)
	EnsureDesktopMCP()
}

type ProcessEnv interface {
	SystemProxy(context.Context, []string) []string
	ShellProxy(context.Context, []string) []string
}

type resources struct {
	Config
	local  Local
	env    ProcessEnv
	dir    *runtimeowner.Directory
	checks socketChecks
}
