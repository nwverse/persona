package doctor

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

type updateProcess struct {
	PID            int    `json:"pid"`
	Signature      string `json:"signature"`
	Endpoint       string `json:"endpoint"`
	RemoteEndpoint string `json:"remote_endpoint,omitempty"`
	RemoteThread   string `json:"remote_thread,omitempty"`
}

// UpdateProcess is one owner agent process observed during an update inventory
// census. Exported as an alias of the unexported shape so no app-exported-record
// is added.
type UpdateProcess = updateProcess

func processProgName(argv0 string) string {
	if runtime.GOOS != "windows" {
		return filepath.Base(argv0)
	}
	name := strings.TrimRight(argv0, `\/`)
	if i := strings.LastIndexAny(name, `\/:`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	for _, ext := range [...]string{".exe", ".cmd", ".bat"} {
		if base, ok := strings.CutSuffix(name, ext); ok {
			return base
		}
	}
	return name
}

// UpdateProcessCensus lists the owner's agent processes without reading
// environments or emitting command lines. Failure to enumerate is not an empty
// source. When readArgv is nil, ProcessArgv is used.
func UpdateProcessCensus(ctx context.Context, readArgv func(int) ([]string, error)) ([]UpdateProcess, error) {
	if readArgv == nil {
		readArgv = ProcessArgv
	}
	argvByPID, err := ownerProcessArgv(ctx, readArgv)
	if err != nil {
		return nil, err
	}
	return ClassifyUpdateProcesses(ctx, argvByPID, readArgv)
}

// ClassifyUpdateProcesses filters an owner process table down to known agent
// processes, resolving Codex remote-client bindings from kernel argv via readArgv.
func ClassifyUpdateProcesses(ctx context.Context, argvByPID map[int][]string, readArgv func(int) ([]string, error)) ([]UpdateProcess, error) {
	if readArgv == nil {
		readArgv = ProcessArgv
	}
	out := []UpdateProcess{}
	for pid, args := range argvByPID {
		if pid <= 0 || len(args) == 0 {
			continue
		}
		agent := false
		for i, arg := range args {
			if i > 1 {
				break
			}
			name := strings.ToLower(filepath.Base(arg))
			if name == "claude" || name == "codex" || strings.HasSuffix(arg, "/claude-code/cli.js") {
				agent = true
			}
		}
		if !agent {
			continue
		}
		endpoint := ""
		if p, ok := codexdiscovery.ParseArgs(pid, args, ""); ok {
			endpoint = p.Endpoint
		}
		p := UpdateProcess{PID: pid, Signature: UpdateDigest(args), Endpoint: endpoint}
		if processProgName(args[0]) == "codex" && endpoint == "" {
			// ps formats a command for display, losing argument boundaries. Only
			// the kernel argv may establish a remote-client binding.
			argv, err := readArgv(pid)
			if err != nil {
				return nil, fmt.Errorf("terminal process arguments unavailable: pid=%d", pid)
			}
			p.Signature = UpdateDigest(argv)
			p.RemoteEndpoint, p.RemoteThread = UpdateRemoteResume(argv)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, ctx.Err()
}
