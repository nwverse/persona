package companions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/launchhook"
)

// FindAgyExecutable finds an installed `agy` CLI binary without spawning a login shell.
func FindAgyExecutable(home string, dirs []string) string {
	bin := "agy"
	if runtime.GOOS == "windows" {
		bin = "agy.exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	candidates := []string{filepath.Join(home, ".local", "bin", bin)}
	for _, dir := range dirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates, filepath.Join(home, ".volta", "bin", bin))
	candidates = append(candidates, launchhook.NvmBinPaths(filepath.Join(home, ".nvm", "versions", "node"), bin)...)
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}

func agyJSVersion(ctx context.Context, js light.JSRuntime) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, js.Path(), "-e", "import('node:sqlite').then(()=>process.stdout.write(process.versions.node),()=>process.exit(1))")
	cmd.Env = js.Env(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("Node.js 22.5+ with node:sqlite required")
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "", errors.New("no version")
	}
	return v, nil
}

func (r *resources) findJS(ctx context.Context) (light.JSRuntime, error) {
	var cands []light.JSRuntime
	if p := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); p != "" {
		cands = append(cands, light.NewJSRuntime(p, "PERSONA_NODEJS", !light.IsNodeBinary(p)))
	}
	if p, err := exec.LookPath("node"); err == nil {
		cands = append(cands, light.NewJSRuntime(p, "PATH", false))
	}
	for _, p := range light.CommonNodePaths(r.dirs, r.distro, light.Home(), launchhook.FnmNodePaths) {
		cands = append(cands, light.NewJSRuntime(p, "installed", false))
	}
	seen := map[string]bool{}
	var tried []string
	for _, c := range cands {
		if seen[c.Path()] {
			continue
		}
		seen[c.Path()] = true
		if st, err := os.Stat(c.Path()); err != nil || st.IsDir() {
			continue
		}
		_, err := agyJSVersion(ctx, c)
		if err != nil {
			tried = append(tried, c.Path()+": "+err.Error())
			continue
		}
		return c, nil
	}
	if len(tried) > 0 {
		return light.JSRuntime{}, fmt.Errorf("no usable Node.js (%s)", strings.Join(tried, "; "))
	}
	return light.JSRuntime{}, errors.New("no Node.js found (set PERSONA_NODEJS)")
}
