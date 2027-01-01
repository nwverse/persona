package modelswitch

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// ExecutableOnDisk finds a CLI on PATH or in the usual install locations without running shell startup files.
func ExecutableOnDisk(bin string, agentSystemDirs []string, distroNodeDir string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home := light.Home()
	var candidates []string
	if jsEnv := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); jsEnv != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(jsEnv), bin))
	}
	candidates = append(candidates, filepath.Join(home, ".local", "bin", bin))
	if runtime.GOOS == "windows" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", bin+".exe"))
		if bin == "codex" {
			if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
				candidates = append(candidates, filepath.Join(local, "Programs", "OpenAI", "Codex", "bin", "codex.exe"))
			}
			candidates = append(candidates, codexstart.BundledAppCLI())
		}
	}
	for _, dir := range agentSystemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates,
		filepath.Join(home, ".claude", "local", bin),
		filepath.Join(home, ".volta", "bin", bin),
	)
	for _, dir := range light.NvmVersionsDirs(home) {
		candidates = append(candidates, light.NvmBinPaths(dir, bin)...)
	}
	for _, np := range light.CommonNodePaths(agentSystemDirs, distroNodeDir, home, light.FnmNodePaths) {
		candidates = append(candidates, filepath.Join(filepath.Dir(np), bin))
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}
