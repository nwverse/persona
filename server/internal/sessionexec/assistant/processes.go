package assistant

// Processes indexes a live conversation by its public session and by the
// provisional key used before a thread is assigned. Its owner serializes
// updates together with turn recovery and spare selection.
type Processes[P comparable] struct {
	BySession map[string]P
	ByKey     map[string]P
}

func (d *Processes[P]) Register(id, key string, p P) {
	if id != "" {
		if d.BySession == nil {
			d.BySession = map[string]P{}
		}
		d.BySession[id] = p
	}
	if key != "" {
		if d.ByKey == nil {
			d.ByKey = map[string]P{}
		}
		d.ByKey[key] = p
	}
}

// Forget removes only the exiting generation. The two names can be
// reassigned independently when a new process resumes the same session.
func (d *Processes[P]) Forget(id, key string, p P) bool {
	if key != "" && d.ByKey[key] == p {
		delete(d.ByKey, key)
	}
	if current, ok := d.BySession[id]; ok && current == p {
		delete(d.BySession, id)
		return true
	}
	return false
}

// Drain transfers session ownership and drops all provisional keys.
func (d *Processes[P]) Drain() map[string]P {
	active := d.BySession
	*d = Processes[P]{BySession: map[string]P{}, ByKey: map[string]P{}}
	return active
}
