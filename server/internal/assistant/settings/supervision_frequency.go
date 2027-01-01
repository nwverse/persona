package settings

import "slices"

// SupervisionIntervalKey is how many minutes at least pass between two supervision rounds of one conversation
// (#52130). Zero, the default, follows up as it happens.
const SupervisionIntervalKey = "assistant.supervision_interval_minutes"

// MaxSupervisionIntervalMinutes is the longest interval, a day.
const MaxSupervisionIntervalMinutes = 1440

// SupervisionIntervalMinutesOf is the saved interval, and as it happens when nothing valid is saved.
func SupervisionIntervalMinutesOf(value *int) int {
	if value == nil || !ValidSupervisionInterval(value) {
		return 0
	}
	return *value
}

// ValidSupervisionInterval reports whether minutes may be saved as an interval; nil saves none.
func ValidSupervisionInterval(minutes *int) bool {
	return minutes == nil || *minutes >= 0 && *minutes <= MaxSupervisionIntervalMinutes
}

// SupervisionFrequencyCustom stands for a follow-up timing that is none of the choices.
const SupervisionFrequencyCustom = "custom"

type supervisionFrequency struct {
	name    string
	minutes int
}

var supervisionFrequencies = []supervisionFrequency{{"immediate", 0}, {"every_10", 10}, {"every_30", 30}, {"every_60", 60}}

// SupervisionFrequencyMinutes is the interval of the choice called name; false for no such choice, custom included.
func SupervisionFrequencyMinutes(name string) (int, bool) {
	i := slices.IndexFunc(supervisionFrequencies, func(f supervisionFrequency) bool { return f.name == name })
	if i < 0 {
		return 0, false
	}
	return supervisionFrequencies[i].minutes, true
}

// SupervisionFrequencyOf is the choice that an interval of minutes is. tuned says that older digest or batch settings
// are in effect too, which no choice has.
func SupervisionFrequencyOf(minutes int, tuned bool) string {
	i := slices.IndexFunc(supervisionFrequencies, func(f supervisionFrequency) bool { return f.minutes == minutes })
	if i < 0 || tuned {
		return SupervisionFrequencyCustom
	}
	return supervisionFrequencies[i].name
}

// ChooseSupervisionFrequency puts the interval of the choice called name (nil for none) into minutes, and reports
// whether what was asked for is valid: a known choice or a valid interval, not both.
func ChooseSupervisionFrequency(name *string, minutes **int) bool {
	if name == nil {
		return ValidSupervisionInterval(*minutes)
	}
	n, ok := SupervisionFrequencyMinutes(*name)
	if !ok || *minutes != nil {
		return false
	}
	*minutes = &n
	return true
}

// SaveSupervisionFrequency saves what ChooseSupervisionFrequency took: minutes into interval. A choice by name is all there
// is to the timing, so older digest settings that are in effect (tuned) give way to it: digest is switched off.
func SaveSupervisionFrequency(name *string, minutes *int, interval **int, digest **bool, tuned bool) {
	if minutes != nil {
		*interval = minutes
	}
	if name != nil && tuned {
		off := false
		*digest = &off
	}
}
