package settings

// How closely finished work is checked (#52143): the depth of a review. Each level also chooses which supervision
// signals are sent.
const (
	SupervisionLight    = "light"
	SupervisionStandard = "standard"
	SupervisionClose    = "close"
	// SupervisionIntensityCustom stands for a depth whose signals were chosen apart from it.
	SupervisionIntensityCustom = "custom"
)

// supervisionLevelMode is the automatic supervision mode that level chooses; false for no such level.
func supervisionLevelMode(level string) (mode string, ok bool) {
	switch level {
	case SupervisionLight:
		return SupervisionModeOutcomes, true
	case SupervisionStandard, SupervisionClose:
		return SupervisionModeAll, true
	}
	return "", false
}

// ChooseSupervisionIntensity puts the mode of level (nil for none) into mode, and reports whether what was asked for is
// valid: a known level, without a mode beside it.
func ChooseSupervisionIntensity(level, mode *string) bool {
	if level == nil {
		return true
	}
	chosen, ok := supervisionLevelMode(*level)
	if !ok || *mode != "" {
		return false
	}
	*mode = chosen
	return true
}

// SupervisionIntensityOf is the level that depth with mode is.
func SupervisionIntensityOf(depth, mode string) string {
	if chosen, ok := supervisionLevelMode(depth); !ok || chosen != mode {
		return SupervisionIntensityCustom
	}
	return depth
}
