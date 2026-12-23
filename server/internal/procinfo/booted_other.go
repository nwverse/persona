//go:build !darwin && !windows

package procinfo

import "time"

func booted() (time.Time, bool) { return bootTime() }
