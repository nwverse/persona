package extwire

import "time"

// DirectUsageSource describes an installed extension contribution that can supply usage directly.
type DirectUsageSource struct {
	Extension, Contribution, Name string
	UpdatedAt                     time.Time
}
