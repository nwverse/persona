package entry

import "strings"

// SupersededByFlag records the newer entry that replaced this one.
const SupersededByFlag = "superseded_by:"

// SupersededByID returns the replacement recorded on e, if any.
func SupersededByID(e *Entry) string {
	if e == nil {
		return ""
	}
	for _, f := range e.Flags {
		if id, ok := strings.CutPrefix(f, SupersededByFlag); ok {
			return id
		}
	}
	return ""
}

// MarkedWrong reports whether the latest verdict rejects this entry.
func MarkedWrong(e *Entry) bool {
	if e == nil {
		return false
	}
	n := len(e.Verdicts)
	return n > 0 && e.Verdicts[n-1].Mark == "wrong"
}

// Invalid reports whether an entry is kept out of normal use because a valid
// interval ended, it was superseded, or it retired. Wrong-marked entries have
// their own review state; deleted and merged entries belong to other lists.
func Invalid(e *Entry) bool {
	return e != nil && !e.Deleted && e.MergedInto == "" && !MarkedWrong(e) && invalidityEnded(e)
}

func invalidityEnded(e *Entry) bool {
	return e.ValidTo != "" || (e.Vt != nil && e.Vt.T != "") ||
		SupersededByID(e) != "" || e.Status == Retired
}

// RestoreInvalid clears one entry's ended validity interval and supersession.
// For an ended interval it also reverses a wrong verdict on that entry. A
// wrong-only retirement with no ended interval is left for the ordinary right
// action, so its prior retirement is preserved. The returned replacement is
// informational: callers apply the rule that restoring an old replacement
// also retires the current one.
func RestoreInvalid(e *Entry, v Verdict) (replacement string, changed bool) {
	if e == nil {
		return "", false
	}
	replacement = SupersededByID(e)
	wasWrong := MarkedWrong(e)
	timeEnded := e.ValidTo != "" || (e.Vt != nil && e.Vt.T != "") || replacement != ""
	if !timeEnded && !(e.Status == Retired && !wasWrong) {
		return replacement, false
	}
	if e.ValidTo != "" {
		e.ValidTo = ""
		changed = true
	}
	if e.Vt != nil && e.Vt.T != "" {
		vt := *e.Vt
		vt.T = ""
		e.Vt = &vt
		changed = true
	}
	if replacement != "" {
		e.Flags = deleteFlagPrefix(e.Flags, SupersededByFlag)
		changed = true
	}
	if wasWrong && e.RestoreWrong(v) {
		changed = true
	}
	if e.Status == Retired && (timeEnded || !wasWrong) {
		e.Status = Stable
		e.StatusAt = v.At
		changed = true
	}
	if changed && !sameVerdict(e, v) {
		e.Verdicts = append(e.Verdicts, v)
	}
	if changed {
		e.Updated = v.At
	}
	return replacement, changed
}

func sameVerdict(e *Entry, v Verdict) bool {
	n := len(e.Verdicts)
	if n == 0 {
		return false
	}
	last := e.Verdicts[n-1]
	return last.Mark == v.Mark && last.By == v.By && last.At == v.At && last.Note == v.Note
}

// RetireAsReplacement applies the inverse supersession when an older entry is
// restored. Only the currently live replacement is changed.
func RetireAsReplacement(current *Entry, restoredID, at string) bool {
	if current == nil || restoredID == "" || current.ID == restoredID || !current.Live() {
		return false
	}
	day := at
	if len(day) >= 10 {
		day = day[:10]
	}
	if day == "" {
		return false
	}
	current.ValidTo = day
	if current.Vt == nil {
		current.Vt = &ValidTime{}
	} else {
		vt := *current.Vt
		current.Vt = &vt
	}
	current.Vt.T = day
	if current.Vt.P == "" {
		current.Vt.P = VTPrecDay
	}
	current.Flags = append(current.Flags, SupersededByFlag+restoredID)
	current.Updated = at
	return true
}

func deleteFlagPrefix(fs []string, prefix string) []string {
	out := fs[:0]
	for _, f := range fs {
		if !strings.HasPrefix(f, prefix) {
			out = append(out, f)
		}
	}
	return out
}
