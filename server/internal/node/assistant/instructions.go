package assistant

import (
	"github.com/nwverse/persona/server/internal/assistantskills"
)

// NoAskStale reports whether a Claude process's granted-skill --allowedTools rules changed
// since the process started (#16265): a granted skill came, changed or went. Fixed instruction
// files are frozen per conversation in OpeningRecord and never trigger a process restart.
func NoAskStale(agent, cwd, noAskSkills, noAsk string) bool {
	return agent == "claude" && cwd != "" &&
		noAskSkills != "" && assistantskills.NoAskKey(noAskSkills) != noAsk
}
