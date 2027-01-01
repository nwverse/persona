package codexdiscovery

import (
	"errors"
	"slices"
	"strings"
	"unsafe"

	"github.com/nwverse/persona/server/internal/nodeclient"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// Scan lists the codex.exe processes — Codex's native binary, which the CLI's npm shim (node) starts
// and the Codex App bundles as its app-server — with their command line and CODEX_HOME / HERDR_PANE_ID. ok is false when
// the process table could not be walked, or a codex.exe of this session could not be read: it may hold a rollout.
func Scan() ([]Process, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, false
	}
	defer windows.CloseHandle(snap)
	var out []Process
	ok := true
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		img := hostproc.ImageName(windows.UTF16ToString(e.ExeFile[:]))
		if img != "codex" && img != "chatgpt" {
			continue
		}
		p, rerr := hostproc.ReadWinProc(e.ProcessID, []string{"CODEX_HOME", nodeclient.HerdrPaneEnv, nodeclient.HerdrCorePaneEnv, nodeclient.TernPaneEnv, "ORCA_TERMINAL_HANDLE", nodeclient.OrcaPaneEnv, nodeclient.OrcaLegacyPaneEnv})
		if rerr != nil {
			if hostproc.HereProcessReadable(int(e.ProcessID)) {
				ok = false
			}
			continue
		}
		argv := p.Argv()
		if img == "codex" && (len(argv) == 0 || ProgName(argv[0]) != "codex") {
			// The image is codex.exe whatever its command line calls it.
			argv = append([]string{"codex.exe"}, argv[min(len(argv), 1):]...)
		}
		if cp, isCodex := ParseArgs(int(e.ProcessID), argv, envListing(p.Env())); isCodex && (img == "codex" || cp.Desktop) {
			out = append(out, cp)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return out, false
	}
	slices.SortFunc(out, func(a, b Process) int { return a.PID - b.PID })
	return out, ok
}

// envListing writes picked variables as an environment listing (NAME=value, NUL-separated) for the parsers shared
// with /proc and ps.
func envListing(env map[string]string) string {
	var b strings.Builder
	for k, v := range env {
		b.WriteString(k + "=" + v + "\x00")
	}
	return b.String()
}
