// Command feishu-meeting-notes starts the packaged collector on a Persona node.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func main() {
	python, err := exec.LookPath("python3")
	if err != nil {
		os.Exit(1)
	}
	executable, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	script := filepath.Join(filepath.Dir(executable), "..", "src", "runtime.py")
	if err := syscall.Exec(python, []string{python, "-I", "-B", script, "node"}, os.Environ()); err != nil {
		os.Exit(1)
	}
}
