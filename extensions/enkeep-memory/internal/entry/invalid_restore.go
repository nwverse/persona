package entry

import "strings"

const supersededByFlag = "superseded_by:"

// SupersededByID returns the newer entry that replaced e.
func SupersededByID(e *Entry) string {
	if e == nil {
		return ""
	}
	for _, f := range e.Flags {
		if id, ok := strings.CutPrefix(f, supersededByFlag); ok {
			return id
		}
	}
	return ""
}

// Invalid reports whether an ended interval, supersession or retirement keeps e out of normal use.
// Deleted, merged and wrong-marked entries belong to their own actions and lists.
func Invalid(e *Entry) bool {
	if e == nil || e.Deleted || e.MergedInto != "" {
		return false
	}
	if n := len(e.Verdicts); n > 0 && e.Verdicts[n-1].Mark == "wrong" {
		return false
	}
	return e.ValidTo != "" || (e.Vt != nil && e.Vt.T != "") || SupersededByID(e) != "" || e.Status == Retired
}

// RestoreInvalid restores only e and returns its recorded replacement.
func RestoreInvalid(e *Entry, at string) (string, bool) {
	if !Invalid(e) {
		return "", false
	}
	replacement := SupersededByID(e)
	e.ValidTo = ""
	if e.Vt != nil && e.Vt.T != "" {
		vt := *e.Vt
		vt.T = ""
		e.Vt = &vt
	}
	if replacement != "" {
		flags := e.Flags[:0]
		for _, f := range e.Flags {
			if !strings.HasPrefix(f, supersededByFlag) {
				flags = append(flags, f)
			}
		}
		e.Flags = flags
	}
	if e.Status == Retired {
		e.Status = Stable
		e.StatusAt = at
	}
	e.Updated = at
	return replacement, true
}

// LiveReplacement follows supersession to the first live replacement.
// A missing, deleted or merged link, or a cycle, stops the walk.
func LiveReplacement(root, id string, get func(string) *Entry) string {
	seen := map[string]bool{root: true}
	for id != "" && !seen[id] {
		seen[id] = true
		e := get(id)
		if e == nil || e.Deleted || e.MergedInto != "" {
			return ""
		}
		if e.Live() {
			return id
		}
		id = SupersededByID(e)
	}
	return ""
}

// RetireReplacement deactivates only the currently live replacement.
func RetireReplacement(e *Entry, oldID, at string) {
	if e == nil || !e.Live() || oldID == "" || len(at) < 10 {
		return
	}
	e.ValidTo = at[:10]
	if e.Vt == nil {
		e.Vt = &ValidTime{}
	} else {
		vt := *e.Vt
		e.Vt = &vt
	}
	e.Vt.T = at[:10]
	if e.Vt.P == "" {
		e.Vt.P = VTPrecDay
	}
	e.Flags = append(e.Flags, supersededByFlag+oldID)
	e.Updated = at
}
