package entry

import (
	"strings"
	"time"
)

const beforeWrongStatus = "wrong_status:"
const ownerReleasePrefix = "owner_release:"

// SetOwnerRelease records the write instant (UTC RFC3339) and the owner-local
// date through which content lineage marks are released for this entry.
func SetOwnerRelease(e *Entry, at, localDay string) {
	if e != nil {
		e.Flags = append(e.Flags, ownerReleasePrefix+at+"|"+localDay)
	}
}

// OwnerRelease returns the latest valid release record.
func OwnerRelease(e *Entry) (time.Time, string, bool) {
	if e == nil {
		return time.Time{}, "", false
	}
	for i := len(e.Flags) - 1; i >= 0; i-- {
		value, ok := strings.CutPrefix(e.Flags[i], ownerReleasePrefix)
		if !ok {
			continue
		}
		at, day, ok := strings.Cut(value, "|")
		if !ok {
			continue
		}
		instant, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			continue
		}
		if _, err := time.Parse("2006-01-02", day); err != nil {
			continue
		}
		return instant, day, true
	}
	return time.Time{}, "", false
}

func HasOwnerRelease(e *Entry) bool {
	_, _, ok := OwnerRelease(e)
	return ok
}

// MarkWrong retires the entry and remembers the status that a right verdict
// should restore. An already retired entry keeps its original retirement.
func (e *Entry) MarkWrong(v Verdict) bool {
	wrong := len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong"
	if wrong && e.Status == Retired {
		return false
	}
	if !wrong {
		e.Verdicts = append(e.Verdicts, v)
	}
	if e.Status != Retired {
		e.Flags = append(e.Flags, beforeWrongStatus+string(e.Status))
		e.Status, e.StatusAt = Retired, v.At
	}
	e.Updated = v.At
	return true
}

// RestoreWrong reverses the retirement owned by the wrong verdict.
func (e *Entry) RestoreWrong(v Verdict) bool {
	changed := len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong"
	for i, flag := range e.Flags {
		if status, ok := strings.CutPrefix(flag, beforeWrongStatus); ok {
			e.Status, e.StatusAt = Status(status), v.At
			e.Flags = append(e.Flags[:i], e.Flags[i+1:]...)
			changed = true
			break
		}
	}
	if !changed {
		return false
	}
	e.Verdicts = append(e.Verdicts, v)
	e.Updated = v.At
	return true
}
