package doctor

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// shorten cuts s to at most n runes, with … when it cut.
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Stable fixed-item / check names shared with the web grouping table.
const (
	// agyHooksCheckName is the Antigravity global hooks check and its --fix fixed item.
	agyHooksCheckName = "agy-hooks"
	// launchdCheckName is the LaunchAgent ProcessType check name.
	launchdCheckName = "launchd-process-type"
	// launchdReloadedName is the fixed item reported when the agent was reloaded.
	launchdReloadedName = "launchd-reload"
)

// defaultRestartWait is how long --fix waits for a reloaded node's sockets to answer.
const defaultRestartWait = 15 * time.Second

// SeverityRank orders check statuses for consumers that group or sort by
// severity: fail=2, warn=1, ok=0; an unknown status ranks below ok. The report
// itself keeps the stable check sequence (locked by the golden/order tests);
// this is the reusable severity rule for projections such as the machine page.
func SeverityRank(status string) int {
	switch status {
	case DoctorFail:
		return 2
	case DoctorWarn:
		return 1
	case DoctorOK:
		return 0
	default:
		return -1
	}
}

// SortBySeverity returns a fail-first stable copy of checks. Equal severities
// keep their original relative order.
func SortBySeverity(checks []Check) []Check {
	out := slices.Clone(checks)
	slices.SortStableFunc(out, func(a, b Check) int {
		return SeverityRank(b.Status) - SeverityRank(a.Status)
	})
	return out
}

// notBackChecks marks the socket checks the reloaded node did not bring back in time:
// still failing, but said to be right after a restart, with where the node says why.
func notBackChecks(rep *Report, names []string, wait time.Duration, logPath string, lang i18n.Lang) {
	if wait <= 0 {
		wait = defaultRestartWait
	}
	for i := range rep.Checks {
		c := &rep.Checks[i]
		if c.Status == DoctorOK || !slices.Contains(names, c.Name) {
			continue
		}
		c.Detail = i18n.T(lang, "node-doctor.launchd_not_back_detail", i18n.Args{"detail": c.Detail, "wait": wait})
		if logPath == "" {
			c.Hint = i18n.T(lang, "node-doctor.launchd_not_back_hint")
		} else {
			c.Hint = i18n.T(lang, "node-doctor.launchd_not_back_log_hint", i18n.Args{"path": logPath})
		}
	}
}
