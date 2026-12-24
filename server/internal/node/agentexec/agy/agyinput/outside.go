package agyinput

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ServerTokenEnv is the variable agy's language server reads the CSRF token it asks for from.
const ServerTokenEnv = "ANTIGRAVITY_SERVER_CSRF_TOKEN"

var serverTokenRe = lazyre.New(`(?:^|[\x00\s])` + ServerTokenEnv + `=([^\x00\s]+)`)

// ReadServerToken reads ServerTokenEnv from pid's environment as it was started.
func ReadServerToken(ctx context.Context, pid int) string {
	if m := serverTokenRe.FindSubmatch(ProcEnviron(ctx, pid)); m != nil {
		return string(m[1])
	}
	return ""
}

// ProcEnviron is pid's environment as it was started: /proc/<pid>/environ on Linux, ps -E on macOS (the command line
// comes first there). Only the same user's processes answer.
func ProcEnviron(ctx context.Context, pid int) []byte {
	if runtime.GOOS == "linux" {
		env, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		return env
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	env, _ := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return env
}

// ProbeLSHealth: addr answers agy's language server health check over plain HTTP (its other port speaks HTTPS).
// No token goes with it.
func ProbeLSHealth(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// AgyTerminalEnv is env for `personad agy`: agy started with a fresh random token for its language server, unless env
// names a non-empty one already (an agy started from another one's terminal keeps it). Empty or whitespace-only entries
// are stripped so an exported blank variable does not leave agy unreachable from the phone.
func AgyTerminalEnv(env []string, token string) []string {
	prefix := ServerTokenEnv + "="
	out := make([]string, 0, len(env)+1)
	kept := false
	for _, kv := range env {
		if val, ok := strings.CutPrefix(kv, prefix); ok {
			if strings.TrimSpace(val) == "" {
				continue
			}
			kept = true
		}
		out = append(out, kv)
	}
	if !kept && token != "" {
		out = append(out, prefix+token)
	}
	return out
}
