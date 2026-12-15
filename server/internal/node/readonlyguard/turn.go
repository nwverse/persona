package readonlyguard

import (
	"crypto/sha256"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// DenialKey distinguishes commands locally. It never contains raw input.
type DenialKey struct {
	tool, reason string
	command      [32]byte
}

func RefusalKey(tool string, verdict readonlycmd.Verdict, input json.RawMessage) DenialKey {
	key := DenialKey{tool: tool, reason: verdict.Code}
	if tool == "Bash" {
		name := verdict.Subject
		if name == "Bash" {
			name = ""
			var line string
			if raw, ok := shellread.InputCommand(input, false); ok && json.Unmarshal(raw, &line) == nil {
				name = shellread.SingleCommandName(line)
			}
		}
		if name != "" {
			key.command = sha256.Sum256([]byte(name))
		}
	}
	return key
}

// Turn tracks consecutive denials independently for the parent and each child.
type Turn struct {
	workers map[string]refusal
	replays map[[2]string]bool
	alerted bool
}

type refusal struct {
	key   DenialKey
	use   string
	batch string
}

func (t *Turn) Refuse(agent, use string, messages ToolMessages, key DenialKey) (stop, alert bool) {
	event := [2]string{agent, use}
	if stopped, seen := t.replays[event]; seen && use != "" {
		return stopped, false
	}
	prior, seen := t.workers[agent]
	batch := messages.byUse[use]
	priorBatch := prior.batch
	if recorded := messages.byUse[prior.use]; recorded != "" {
		priorBatch = recorded
		if batch == "" {
			// Claude writes transcript rows asynchronously. An assistant row after the
			// previous tool call can identify this batch before its tool row appears.
			batch = messages.latest
		}
	}
	stop = seen && prior.key == key && priorBatch != "" && batch != "" && priorBatch != batch &&
		(key.tool != "Bash" || key.command != [32]byte{})
	if t.workers == nil {
		t.workers = make(map[string]refusal)
	}
	t.workers[agent] = refusal{key: key, use: use, batch: messages.byUse[use]}
	if use != "" {
		if t.replays == nil {
			t.replays = make(map[[2]string]bool)
		}
		t.replays[event] = stop
	}
	alert = stop && !t.alerted
	t.alerted = t.alerted || alert
	return stop, alert
}

func (t *Turn) Progress(agent string) {
	delete(t.workers, agent)
}
