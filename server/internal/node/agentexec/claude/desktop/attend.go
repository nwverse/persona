package desktop

import (
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// bundleID is Claude Desktop's application bundle id (the value lsappinfo
// reports for the front app).
const bundleID = "com.anthropic.claudefordesktop"

var attendedOverride func() bool

// OverrideAttendedForTest replaces the attendance probe for tests and returns
// a restore function.
func OverrideAttendedForTest(fn func() bool) func() {
	old := attendedOverride
	attendedOverride = fn
	return func() { attendedOverride = old }
}

// AttendedNow reports whether Claude Desktop is currently attended by an active
// user, honoring any test override before consulting the platform probe.
func AttendedNow() bool {
	if attendedOverride != nil {
		return attendedOverride()
	}
	return platformAttendedNow()
}

// attendIdle is how long someone may be idle before the app counts them away:
// the app's own rule for attending a session.
const attendIdle = 5 * time.Minute

var (
	bundleIDLine = lazyre.New(`"CFBundleIdentifier"\s*=\s*"([^"]*)"`)
	hidIdleLine  = lazyre.New(`"HIDIdleTime"\s*=\s*(\d+)`)
)

// frontBundleID is the bundle id in `lsappinfo info -only bundleid` output; ""
// when the output names none.
func frontBundleID(out string) string {
	if m := bundleIDLine.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// hidIdle reads how long the person did nothing from `ioreg -c IOHIDSystem`
// output (HIDIdleTime, in nanoseconds).
func hidIdle(out string) (time.Duration, bool) {
	m := hidIdleLine.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	ns, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(ns), true
}
