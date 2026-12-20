// Package ossandbox restricts a spawned assistant process and its children to
// the engine's required runtime directories and the configured writable roots.
//
//persona:layer application
package ossandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
)

const Command = "assistant-write-sandbox"

var supportedOverride atomic.Pointer[func() bool]

// Supported reports whether the host OS supports process write sandboxing.
func Supported() bool {
	if fn := supportedOverride.Load(); fn != nil && *fn != nil {
		return (*fn)()
	}
	return supportedOS()
}

// SetSupportedForTest replaces Supported for the duration of a test and returns
// a restore function.
func SetSupportedForTest(fn func() bool) func() {
	var next *func() bool
	if fn != nil {
		next = &fn
	}
	prev := supportedOverride.Swap(next)
	return func() { supportedOverride.Store(prev) }
}

// Prefix returns the argv used before a native engine's executable.
func Prefix(bin string, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, errors.New("assistant write sandbox requires writable directories")
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) || root == filepath.VolumeName(root)+string(filepath.Separator) || strings.ContainsAny(root, "\x00\r\n") {
			return nil, errors.New("invalid assistant write sandbox root")
		}
	}
	switch runtime.GOOS {
	case "darwin":
		var profile strings.Builder
		profile.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write-data (literal \"/dev/null\" \"/dev/tty\"))\n")
		for _, root := range roots {
			profile.WriteString("(allow file-write* (subpath " + strconv.Quote(root) + "))\n")
		}
		return []string{"/usr/bin/sandbox-exec", "-p", profile.String()}, nil
	case "linux":
		if !filepath.IsAbs(bin) {
			return nil, errors.New("assistant write sandbox requires an absolute node binary")
		}
		raw, err := json.Marshal(roots)
		if err != nil {
			return nil, err
		}
		return []string{bin, Command, string(raw), "--"}, nil
	default:
		return nil, fmt.Errorf("assistant write sandbox is unavailable on %s", runtime.GOOS)
	}
}

func Run(args []string) error {
	if len(args) < 3 || args[1] != "--" {
		return errors.New("assistant write sandbox requires roots and an executable")
	}
	var roots []string
	if err := json.Unmarshal([]byte(args[0]), &roots); err != nil || len(roots) == 0 {
		return errors.New("invalid assistant write sandbox directories")
	}
	return replaceWithRestrictedProcess(roots, args[2:])
}
