//go:build linux

package hostproc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

var (
	openFilesMu sync.RWMutex
	openFilesFn = defaultProcOpenFiles
)

// SetOpenFilesForTest overrides the process open-file reader used by HasOpenFile and returns a
// restore callback.
func SetOpenFilesForTest(fn func(pid int) []string) func() {
	openFilesMu.Lock()
	prev := openFilesFn
	openFilesFn = fn
	openFilesMu.Unlock()
	return func() {
		openFilesMu.Lock()
		openFilesFn = prev
		openFilesMu.Unlock()
	}
}

func defaultProcOpenFiles(pid int) []string {
	if pid <= 0 {
		return nil
	}
	fdDir := "/proc/" + strconv.Itoa(pid) + "/fd"
	f, err := os.Open(fdDir)
	if err != nil {
		return nil
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		target, err := os.Readlink(fdDir + "/" + name)
		if err != nil || !strings.HasPrefix(target, "/") {
			continue
		}
		target = strings.TrimSuffix(target, " (deleted)")
		out = append(out, target)
	}
	return out
}

// HasOpenFile reports whether pid currently holds targetPath open.
func HasOpenFile(pid int, targetPath string) bool {
	openFilesMu.RLock()
	fn := openFilesFn
	openFilesMu.RUnlock()
	return hasOpenFileWith(pid, targetPath, fn)
}

// hasOpenFileWith reports whether pid holds targetPath open using openFiles.
func hasOpenFileWith(pid int, targetPath string, openFiles func(pid int) []string) bool {
	if pid <= 0 || targetPath == "" || openFiles == nil {
		return false
	}
	wantClean := filepath.Clean(targetPath)
	wantReal := wantClean
	if real, err := filepath.EvalSymlinks(wantClean); err == nil {
		wantReal = real
	}
	for _, p := range openFiles(pid) {
		clean := filepath.Clean(p)
		if clean == wantClean || clean == wantReal {
			return true
		}
	}
	return false
}
