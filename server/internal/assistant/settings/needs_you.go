package settings

import "errors"

// Enabled resolves opt-in controls without changing legacy profiles.
func Enabled(v *bool) bool { return v != nil && *v }

// TTLHours resolves the disabled default. Validation happens at the owner API.
func TTLHours(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// ValidateAskTTL bounds a configurable question lifetime in hours.
func ValidateAskTTL(v *int) error {
	if v != nil && (*v < 0 || *v > 720) {
		return errors.New("ask_todo_ttl_hours must be between 0 and 720")
	}
	return nil
}
