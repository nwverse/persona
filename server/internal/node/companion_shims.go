package node

// Thin delegation shims for the local companion mechanics extracted to
// server/internal/agentexec/light/companion.go. The RuntimeHost supervision loops and the runtime-package store stay
// in the node; these wrappers keep the existing node call sites and tests unchanged.

import (
	"context"
	"io"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
)

func userHome() string { return light.Home() }

func dirExists(p string) bool { return light.DirExists(p) }

func logLines(r io.Reader, f func(string)) { light.LogLines(r, f) }

func isNodeBinary(p string) bool { return light.IsNodeBinary(p) }

func isElectronApp(p string) bool { return light.IsElectronApp(p) }

func paseoHome() string { return light.PaseoHome() }

func readPaseoPid(home string) (paseoPidFile, bool) {
	p, ok := light.ReadPid(home)
	return paseoPidFile{PID: p.PID, Listen: p.Listen}, ok
}

func paseoReachable(ctx context.Context, home string) bool { return light.Reachable(ctx, home) }

func paseoAppPaths(goos, home string) []string { return light.AppPaths(goos, home) }

func bridgeNoise(line string) bool { return light.BridgeNoise(line) }

func bridgeErrorLines(lines []string) string { return light.BridgeErrorLines(lines) }

func lastBridgeLine(lines []string) string { return light.LastBridgeLine(lines) }

func clipNote(s string) string { return light.ClipNote(s) }

func paseoVersionNote(v string) string { return light.PaseoVersionNote(v) }

var paseoMinVersion = light.MinPaseoVersion
