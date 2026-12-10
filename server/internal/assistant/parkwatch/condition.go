package parkwatch

import (
	"errors"
	"strings"
)

// ExternalObject reports whether a structurally validated park names something observable beyond its own target and
// clock. Other kinds have their required contact/URL/watch checked by the root's evidence validator.
func ExternalObject(kind, sourceURL string, otherBinding bool) bool {
	if kind != "date" {
		switch kind {
		case "external_event", "person_reply", "merge_review", "watch":
			return true
		default:
			return false
		}
	}
	return strings.TrimSpace(sourceURL) != "" || otherBinding
}

// Validate applies wire limits and trigger semantics to a new or stored watch condition. It returns the risk and
// normalized timing values even when a later check fails, so the caller can retain a bounded retry interval.
func Validate(machine, command, trigger, match string, exitCode, interval, timeout int) (risk string, normalizedInterval, normalizedTimeout int, err error) {
	if interval == 0 {
		interval = 300
	}
	if timeout == 0 {
		timeout = 30
	}
	normalizedInterval, normalizedTimeout = interval, timeout
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(command) == "" || len(command) > 4096 || strings.ContainsRune(command, 0) {
		return "", interval, timeout, errors.New("watch requires a computer and a command of at most 4096 bytes")
	}
	if interval < 60 || interval > 30*24*60*60 || timeout < 1 || timeout > 120 {
		return "", interval, timeout, errors.New("watch interval must be at least 60 seconds and timeout between 1 and 120 seconds")
	}
	switch trigger {
	case "exit_code":
		if exitCode < 0 || exitCode > 1 {
			return "", interval, timeout, errors.New("watch exit_code must be 0 or 1; other statuses are execution failures")
		}
	case "changed":
	case "match":
		if match == "" || len(match) > 2048 {
			return "", interval, timeout, errors.New("watch match requires a literal of at most 2048 bytes")
		}
	default:
		return "", interval, timeout, errors.New("watch trigger must be exit_code, changed or match")
	}
	var reason string
	risk, reason = ClassifyCommand(command)
	if risk == "forbidden" {
		return risk, interval, timeout, errors.New("watch command refused: " + reason)
	}
	return risk, interval, timeout, nil
}
