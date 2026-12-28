package machinefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
)

// CheckEntryName refuses what cannot be one file's name in a folder. It is the
// standalone canonical form of the node workspace name check, preserving the
// same plain error message.
func CheckEntryName(name string) error {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("%q can't be a file's name", name)
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(name, `\:`) || strings.TrimRight(name, ". ") != name || IsWindowsReservedName(name) {
			return fmt.Errorf("%q can't be a file's name", name)
		}
	}
	return nil
}

// InFolder joins a display path and an entry name the way the app spells paths
// ("~/a/b" + "c" = "~/a/c").
func InFolder(dir, name string) string {
	switch {
	case dir == "":
		return name
	case strings.HasSuffix(dir, "/"):
		return dir + name
	}
	return dir + "/" + name
}

// FolderOf returns the parent directory of shown as the app spells paths.
func FolderOf(shown string) string {
	i := strings.LastIndex(shown, "/")
	switch {
	case i < 0:
		return ""
	case i == 0:
		return "/"
	}
	return shown[:i]
}

// IsSameOrSubdir reports whether dir is parent or a descendant of parent for a
// lexical separator comparison.
func IsSameOrSubdir(dir, parent string, sep byte) bool {
	if parent == "" {
		return false
	}
	if dir == parent {
		return true
	}
	if parent[len(parent)-1] == sep {
		return strings.HasPrefix(dir, parent)
	}
	return strings.HasPrefix(dir, parent+string(sep))
}

// SameRealDir reports whether two existing directory paths refer to the same
// directory (case mismatches, Windows long paths, mount/symlink aliases).
func SameRealDir(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(localpath.LongPath(a))
	if err != nil {
		return false
	}
	bi, err := os.Stat(localpath.LongPath(b))
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// DirIsSameOrSubdir combines lexical containment with an ancestor walk using
// os.SameFile so case/mount aliases cannot bypass self-move/self-copy guards.
func DirIsSameOrSubdir(dir, parent string, parentInfo os.FileInfo) bool {
	if IsSameOrSubdir(dir, parent, filepath.Separator) {
		return true
	}
	if parentInfo == nil || dir == "" {
		return false
	}
	for cur := filepath.Clean(dir); ; {
		if st, err := os.Stat(localpath.LongPath(cur)); err == nil && os.SameFile(parentInfo, st) {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
}

// DirectoryParent stops browsing at a filesystem root, including Windows drives and UNC shares.
func DirectoryParent(path string) string {
	path = filepath.Clean(path)
	parent := filepath.Dir(path)
	if parent == path {
		return ""
	}
	return parent
}

// WithinTaskDirectory reports whether canonical path real is root or a descendant of root.
func WithinTaskDirectory(root, real string) bool {
	rel, err := filepath.Rel(root, real)
	return err == nil && filepath.IsLocal(rel)
}

// HomeSubChain checks whether clean absolute path target is strictly inside home (as written or
// after following home's own symlinks via resolvedHome) and returns the matching home prefix and
// relative path components.
func HomeSubChain(target, home, resolvedHome string) (string, []string, bool) {
	if home == "" {
		return "", nil, false
	}
	candidates := []string{filepath.Clean(home)}
	if resolvedHome != "" {
		candidates = append(candidates, resolvedHome)
	}
	for _, h := range candidates {
		rel, err := filepath.Rel(h, target)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return h, localpath.SplitPath(rel), true
	}
	return "", nil, false
}

// ProtectedFolderTop is the macOS TCC-protected folder's stable directory name
// (Desktop, Documents, Downloads) that path lies under relative to home, or "" when none.
// It is purely lexical and matches case-insensitively because macOS volumes are case-insensitive by default.
func ProtectedFolderTop(path, home string) string {
	if home == "" || path == "" {
		return ""
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	top, _, _ := strings.Cut(rel, string(filepath.Separator))
	switch {
	case strings.EqualFold(top, "Desktop"):
		return "Desktop"
	case strings.EqualFold(top, "Documents"):
		return "Documents"
	case strings.EqualFold(top, "Downloads"):
		return "Downloads"
	default:
		return ""
	}
}

// ProtectedFolderLabel returns the legacy Chinese display label for a macOS protected folder name.
func ProtectedFolderLabel(top string) string {
	switch top {
	case "Desktop":
		return "桌面" // i18n-ignore
	case "Documents":
		return "文稿" // i18n-ignore
	case "Downloads":
		return "下载" // i18n-ignore
	default:
		return ""
	}
}

// ExplainDeniedFor turns a macOS TCC permission error under Desktop/Documents/Downloads into
// actionable Full Disk Access instructions for the launch path via ("ssh", "launchd", or "").
// Other errors and other paths pass through unchanged.
func ExplainDeniedFor(path, home, via, exe string, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	name := ProtectedFolderLabel(ProtectedFolderTop(path, home))
	if name == "" {
		return err
	}
	var how string
	switch via {
	case "ssh": // TCC holds what ssh starts to account against sshd-keygen-wrapper, not to personad
		how = "打开 sshd-keygen-wrapper（Persona 经 ssh 在这台 Mac 上运行）" // i18n-ignore
	case "launchd": // a LaunchAgent's program answers for itself and what it starts
		if exe == "" {
			exe = "personad"
		}
		how = "点「+」加上 " + exe + " 并打开它（Persona 后台服务由 launchd 启动，macOS 按这个服务运行的程序给权限；它更新后又读不了的话，把开关关了再打开）" // i18n-ignore
	default:
		how = "打开运行 Persona 的终端或 App" // i18n-ignore
	}
	return fmt.Errorf("macOS 不让 Persona 读「%s」文件夹里的文件。要读的话，在这台 Mac 的「系统设置 › 隐私与安全性 › 完全磁盘访问权限」里"+
		"%s，或者把文件放到别的文件夹（%w）", name, how, err) // i18n-ignore
}
