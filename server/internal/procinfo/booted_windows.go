package procinfo

import (
	"time"

	"golang.org/x/sys/windows"
)

func booted() (time.Time, bool) { return time.Now().Add(-windows.DurationSinceBoot()), true }
