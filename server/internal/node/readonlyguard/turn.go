package readonlyguard

import "crypto/sha256"

// Turn tracks read-only refusals for the parent and each native child. The
// caller serializes updates and replaces the value on the next parent prompt.
type Turn struct {
	denials      map[string]denial
	alerted      bool
	children     map[[32]byte]string
	stoppedChild [32]byte
}

type denial struct {
	tool, reason, use string
	stopped           bool
}

// ChildCopy prevents a repeat when the failed child can be attributed to a
// single brief. Only hashes are retained, and distinct briefs remain eligible.
func (t *Turn) ChildCopy(prompt, use string) bool {
	if prompt == "" || use == "" {
		return false
	}
	hash := sha256.Sum256([]byte(prompt))
	if prior, ok := t.children[hash]; ok {
		return t.stoppedChild == hash && prior != use
	}
	if t.children == nil {
		t.children = make(map[[32]byte]string)
	}
	if len(t.children) < 2 {
		t.children[hash] = use
	}
	return false
}

// Refuse returns whether this worker must stop and whether this is the first
// alert in the parent turn.
func (t *Turn) Refuse(agent, tool, reason, use string) (stop, alert bool) {
	d := t.denials[agent]
	if use != "" && d.use == use {
		return d.stopped, false
	}
	stop = d.tool == tool && d.reason == reason
	if t.denials == nil {
		t.denials = make(map[string]denial)
	}
	t.denials[agent] = denial{tool: tool, reason: reason, use: use, stopped: stop}
	if stop && agent != "" && len(t.children) == 1 {
		for brief := range t.children {
			t.stoppedChild = brief
		}
	}
	alert = stop && !t.alerted
	t.alerted = t.alerted || alert
	return stop, alert
}

func (t *Turn) Progress(agent string) {
	delete(t.denials, agent)
}
