package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

type nodeSockPing struct {
	OK      bool   `json:"ok"`
	Program string `json:"program"`
	Bin     string `json:"bin"`
}

func pingNodeSocket(ctx context.Context, nodeSock string) (nodeSockPing, bool) {
	if nodeSock == "" {
		return nodeSockPing{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, DoctorDialTimeout)
	defer cancel()
	line, err := nodeclient.DialAt(ctx, nodeSock, nodeclient.Request{Kind: "ping"})
	if err != nil {
		return nodeSockPing{}, false
	}
	var pong nodeSockPing
	if json.Unmarshal(line, &pong) != nil || !pong.OK {
		return nodeSockPing{}, false
	}
	return pong, true
}

// SplitProgramsDisabled reports whether split-binary program resolution is
// explicitly disabled via PERSONA_SPLIT_PROGRAMS=0.
func SplitProgramsDisabled() bool {
	return strings.TrimSpace(identity.Getenv("PERSONA_SPLIT_PROGRAMS")) == "0"
}

// ExecName appends .exe on Windows when program does not already carry it.
func ExecName(program string) string {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(program), ".exe") {
		return program + ".exe"
	}
	return program
}

// IsExecutableFileInfo reports whether st describes a runnable regular file on
// the current operating system.
func IsExecutableFileInfo(st os.FileInfo) bool {
	return st != nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode().Perm()&0o111 != 0)
}

func isRunnableRegularFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && IsExecutableFileInfo(st)
}

// IsDaemonProgram reports whether bin names the personad daemon binary (or its
// legacy compatibility binary name).
func IsDaemonProgram(bin string) bool {
	if bin == "" {
		return false
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(bin)), ".exe")
	return name == nodeproto.ProgramPersonad || name == compat.DaemonBinary
}

func siblingNodeProgram(home, dir, selfBin, program string) string {
	name := ExecName(program)
	var candidates []string
	if dir != "" {
		candidates = append(candidates, filepath.Join(dir, "bin", name))
	}
	if selfBin != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(selfBin), name))
	}
	for _, candidate := range candidates {
		if isRunnableRegularFile(candidate) {
			return localpath.AgentProgram(candidate, home, dir)
		}
	}
	return ""
}

// ResolveNodeProgram resolves the executable path that owns the node's
// generated config on this machine (handling split-binary installs where
// persona-node serves node.sock while personad invokes doctor).
func ResolveNodeProgram(ctx context.Context, nodeSock, home, dir, selfBin string) string {
	if pong, ok := pingNodeSocket(ctx, nodeSock); ok {
		if pong.Bin != "" && filepath.IsAbs(pong.Bin) && isRunnableRegularFile(pong.Bin) {
			return pong.Bin
		}
		switch pong.Program {
		case nodeproto.ProgramPersonaNode:
			if sibling := siblingNodeProgram(home, dir, selfBin, nodeproto.ProgramPersonaNode); sibling != "" {
				return sibling
			}
		case nodeproto.ProgramPersonad:
			return selfBin
		}
	}
	if !SplitProgramsDisabled() && IsDaemonProgram(selfBin) {
		if sibling := siblingNodeProgram(home, dir, selfBin, nodeproto.ProgramPersonaNode); sibling != "" {
			return sibling
		}
	}
	return selfBin
}
