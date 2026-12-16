package codexgoal

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
)

// GoalEvent is one parsed thread_goal_updated rollout event in file order. Fields stay private to
// keep the library's exported surface free of application record shapes.
type GoalEvent struct {
	status string
	digest string // sha256 of the raw rollout line, matching the node's guard digest
}

// Status returns the normalized goal status.
func (e GoalEvent) Status() string { return e.status }

// Digest returns the raw-line digest.
func (e GoalEvent) Digest() string { return e.digest }

// ParseGoalEvents scans rollout lines and returns every thread_goal_updated event that carries a
// goal status, in order. It is deliberately self-contained so the node root package adds no
// parsing logic for the wake barrier.
func ParseGoalEvents(path string) ([]GoalEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []GoalEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"thread_goal_updated"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Goal *struct {
					Status string `json:"status"`
				} `json:"goal"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.Type != "thread_goal_updated" || l.Payload.Goal == nil {
			continue
		}
		sum := sha256.Sum256(line)
		out = append(out, GoalEvent{status: normalize(l.Payload.Goal.Status), digest: hex.EncodeToString(sum[:])})
	}
	return out, sc.Err()
}

func normalize(status string) string {
	switch status {
	case "usageLimited":
		return "usage_limited"
	case "budgetLimited":
		return "budget_limited"
	default:
		return status
	}
}

// LastPauseTransition returns the digest of the last event that moved the goal into "paused" from
// a different status. Codex rewrites the paused goal on every usage update with a fresh digest, so
// matching the latest event would misattribute a guard pause after the first usage refresh; the
// transition event is the stable anchor of the pause action. It returns "" when no pause transition
// exists.
func LastPauseTransition(events []GoalEvent) string {
	var last string
	prev := ""
	for _, e := range events {
		if e.status == "paused" && prev != "paused" {
			last = e.digest
		}
		prev = e.status
	}
	return last
}

// CurrentStatus returns the status of the last goal event ("" when none).
func CurrentStatus(events []GoalEvent) string {
	if len(events) == 0 {
		return ""
	}
	return events[len(events)-1].status
}
