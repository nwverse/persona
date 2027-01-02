package managerconf

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
)

const (
	// BuiltinSystemdQueryTimeout bounds each read-only systemctl inspection step.
	BuiltinSystemdQueryTimeout = 3 * time.Second
	// BuiltinSystemdShowMaxBytes caps output accepted from `systemctl --user show`.
	BuiltinSystemdShowMaxBytes = 16 * 1024
	// BuiltinSystemdCatMaxBytes caps output accepted from `systemctl --user cat`.
	BuiltinSystemdCatMaxBytes = 64 * 1024
)

// BuiltinLogPath returns the fixed manager.log path under dataDir for the built-in assistant.
func BuiltinLogPath(dataDir string) string {
	return filepath.Join(DefaultDir(dataDir), "manager.log")
}

// BuiltinLogRelParts returns the fixed relative path segments from dataDir to manager.log.
func BuiltinLogRelParts() []string {
	return []string{"managers", assistantwire.AssistantID, "manager.log"}
}

// BuiltinSystemdUnits returns the canonical and legacy systemd unit file names for the built-in assistant.
func BuiltinSystemdUnits() []string {
	return []string{
		BuiltinService + ".service",
		compat.LegacyManagerUnit(assistantwire.AssistantID),
	}
}

// BuiltinSystemdUnitFile maps a built-in assistant service identifier (with or without .service)
// to its canonical systemd unit file name. All other unit names return ("", false).
func BuiltinSystemdUnitFile(name string) (string, bool) {
	legacyUnit := compat.LegacyManagerUnit(assistantwire.AssistantID)
	legacyBase := strings.TrimSuffix(legacyUnit, ".service")
	switch name {
	case BuiltinService + ".service", BuiltinService:
		return BuiltinService + ".service", true
	case legacyUnit, legacyBase:
		return legacyUnit, true
	default:
		return "", false
	}
}

// BuiltinSystemdShowArgs returns the read-only `systemctl` arguments that query properties
// exposed across systemd 240/241+ (including hosts where *File/*FileToAppend are not readable properties).
func BuiltinSystemdShowArgs(unit string) []string {
	return []string{
		"--user", "show",
		"-p", "LoadState",
		"-p", "NeedDaemonReload",
		"-p", "StandardOutput",
		"-p", "StandardError",
		"--", unit,
	}
}

// BuiltinSystemdCatArgs returns the read-only `systemctl` arguments that print the active unit
// fragment and all drop-ins in systemd load order without invoking a pager.
func BuiltinSystemdCatArgs(unit string) []string {
	return []string{"--user", "cat", "--no-pager", "--", unit}
}

// BuiltinSystemdUnitUsesLogFile reports whether unit is loaded in user systemd and confirmed to
// append its built-in assistant logs to expectedLog.
//
// Verification combines two bounded, read-only systemd queries:
//  1. `systemctl --user show` confirms LoadState=loaded, NeedDaemonReload!=yes, and that the live
//     effective stderr mode is "append" (rejecting journald, pre-240 defaults, overwrite "file" mode,
//     or stale units needing daemon-reload).
//  2. `systemctl --user cat --no-pager` verifies that the effective [Service] directive across the
//     unit fragment and all drop-ins targets filepath.Clean(expectedLog) in "append" mode with no
//     unexpanded systemd specifiers.
//
// Any command failure, timeout, truncation, mismatch, or unknown target fails closed (usesFile=false).
func BuiltinSystemdUnitUsesLogFile(
	ctx context.Context,
	unit, expectedLog string,
	run func(ctx context.Context, maxBytes int, args ...string) ([]byte, bool, error),
) (usesFile, loaded bool) {
	if unit == "" || !isCleanAbsolutePath(expectedLog) || run == nil {
		return false, false
	}
	sctx, cancelShow := context.WithTimeout(ctx, BuiltinSystemdQueryTimeout)
	showOut, showTrunc, err := run(sctx, BuiltinSystemdShowMaxBytes, BuiltinSystemdShowArgs(unit)...)
	cancelShow()
	if err != nil || showTrunc || len(showOut) == 0 {
		return false, false
	}
	isLoaded, needReload, outMode, errMode := ParseBuiltinSystemdShow(string(showOut))
	if !isLoaded {
		return false, false
	}
	if needReload || errMode != "append" || outMode == "file" {
		return false, true
	}

	cctx, cancelCat := context.WithTimeout(ctx, BuiltinSystemdQueryTimeout)
	catOut, catTrunc, err := run(cctx, BuiltinSystemdCatMaxBytes, BuiltinSystemdCatArgs(unit)...)
	cancelCat()
	if err != nil || catTrunc || len(catOut) == 0 {
		return false, true
	}
	return BuiltinSystemdTargetsExpectedLog(string(showOut), string(catOut), expectedLog), true
}

// ParseBuiltinSystemdShow extracts load state, reload-needed state, and effective output/error
// modes from `systemctl --user show` output.
func ParseBuiltinSystemdShow(showOut string) (loaded, needReload bool, outMode, errMode string) {
	props := make(map[string]string, 8)
	for _, line := range strings.Split(showOut, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		props[k] = v
	}
	loaded = props["LoadState"] == "loaded"
	needReload = props["NeedDaemonReload"] == "yes"
	outMode = props["StandardOutput"]
	errMode = props["StandardError"]
	if errMode == "" || errMode == "inherit" {
		errMode = outMode
	}
	return loaded, needReload, outMode, errMode
}

// BuiltinSystemdTargetsExpectedLog cross-checks `systemctl --user show` output against
// `systemctl --user cat --no-pager` output and returns true only when both agree that the unit
// appends logs to filepath.Clean(expectedLog).
func BuiltinSystemdTargetsExpectedLog(showOut, catOut, expectedLog string) bool {
	if !isCleanAbsolutePath(expectedLog) {
		return false
	}
	loaded, needReload, outMode, errMode := ParseBuiltinSystemdShow(showOut)
	if !loaded || needReload || errMode != "append" || outMode == "file" {
		return false
	}
	stdOut, stdErr, sawHeader := parseSystemdCatServiceStdio(catOut)
	if !sawHeader {
		return false
	}
	want := filepath.Clean(expectedLog)

	effErr := stdErr
	if effErr == "" || effErr == "inherit" {
		effErr = stdOut
	}
	if !matchesSystemdAppendTarget(effErr, want) {
		return false
	}
	if outMode == "append" && !matchesSystemdAppendTarget(stdOut, want) {
		return false
	}
	return true
}

func parseSystemdCatServiceStdio(catOut string) (stdOut, stdErr string, sawHeader bool) {
	inService := false
	continuing := false
	var pending string

	processLine := func(line string) {
		if len(line) >= 2 && line[0] == '[' && line[len(line)-1] == ']' {
			inService = (line == "[Service]")
			return
		}
		if !inService {
			return
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "StandardOutput":
			stdOut = val
		case "StandardError":
			stdErr = val
		}
	}

	for _, rawLine := range strings.Split(catOut, "\n") {
		rawLine = strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			if !continuing && strings.HasPrefix(rawLine, "# ") && len(strings.TrimSpace(rawLine[2:])) > 0 {
				sawHeader = true
			}
			continue
		}
		if continuing {
			pending += " " + trimmed
		} else {
			if trimmed == "" {
				continue
			}
			pending = trimmed
		}
		if strings.HasSuffix(pending, "\\") {
			pending = strings.TrimSuffix(pending, "\\")
			continuing = true
			continue
		}
		continuing = false
		processLine(pending)
		pending = ""
	}
	if continuing && pending != "" {
		processLine(pending)
	}
	return stdOut, stdErr, sawHeader
}

func matchesSystemdAppendTarget(directive, wantCleanPath string) bool {
	rawPath, ok := strings.CutPrefix(directive, "append:")
	if !ok {
		return false
	}
	unescaped, ok := unescapeSystemdPercent(rawPath)
	if !ok || !isCleanAbsolutePath(unescaped) {
		return false
	}
	return filepath.Clean(unescaped) == wantCleanPath
}

func unescapeSystemdPercent(raw string) (string, bool) {
	if !strings.ContainsRune(raw, '%') {
		return raw, true
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] != '%' {
			b.WriteByte(raw[i])
			continue
		}
		if i+1 >= len(raw) || raw[i+1] != '%' {
			return "", false
		}
		b.WriteByte('%')
		i++
	}
	return b.String(), true
}

func isCleanAbsolutePath(p string) bool {
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}
