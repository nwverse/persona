// Package readonlyguard tracks repeated refusals in runtime hook turns.
//
//persona:layer library
package readonlyguard

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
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
	alerted map[DenialKey]bool
	limit   int
}

type refusal struct {
	key           DenialKey
	use           string
	batch         string
	previousUse   string
	previousBatch string
	count         int
}

func (t *Turn) Refuse(agent, use string, messages ToolMessages, key DenialKey) (stop, alert bool) {
	event := [2]string{agent, use}
	if stopped, seen := t.replays[event]; seen && use != "" {
		return stopped, false
	}
	prior := t.workers[agent]
	batch := messages.byUse[use]
	next := refusal{key: key, use: use, batch: batch, count: 1}
	if prior.count > 0 && prior.key == key && (key.tool != "Bash" || key.command != [32]byte{}) {
		confirmed := messages.byUse[prior.use]
		priorBatch := prior.batch
		if confirmed != "" {
			priorBatch = confirmed
			if batch == "" {
				batch = messages.latest
			}
		}
		next.previousUse, next.previousBatch, next.count = prior.use, priorBatch, prior.count+1
		crossed := priorBatch != "" && batch != "" && priorBatch != batch
		// A delayed tool row can reveal a boundary between the two preceding refusals.
		previousBatch := cmp.Or(messages.byUse[prior.previousUse], prior.previousBatch)
		delayed := previousBatch != "" && confirmed != "" && previousBatch != confirmed
		stop = crossed || delayed || next.count >= assistantwire.EffectiveReadonlyRetryLimit(t.limit)
	}
	if t.workers == nil {
		t.workers = make(map[string]refusal)
	}
	t.workers[agent] = next
	if use != "" {
		if t.replays == nil {
			t.replays = make(map[[2]string]bool)
		}
		t.replays[event] = stop
	}
	alert = stop && !t.alerted[key]
	if alert {
		if t.alerted == nil {
			t.alerted = make(map[DenialKey]bool)
		}
		t.alerted[key] = true
	}
	return stop, alert
}

func (t *Turn) Reset() {
	clear(t.workers)
	clear(t.replays)
}

func (t *Turn) SetLimit(limit int) { t.limit = limit }

func (t *Turn) Progress(agent string) {
	delete(t.workers, agent)
}
