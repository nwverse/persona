//go:build windows

package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows os.Rename uses MoveFileEx, which refuses to overwrite a destination that another handle holds open,
// even when the reader shares delete (as internal/transcript readers do in inode_windows.go). FileRenameInfoEx with
// FILE_RENAME_POSIX_SEMANTICS atomically replaces the target under delete-sharing readers while giving the new file
// a distinct NTFS file index. Filesystems without POSIX rename semantics (FAT, older Windows, some network shares)
// fall back to os.Rename, and transient sharing conflicts from non-delete-sharing handles are retried by the caller.
func replaceTranscriptFile(from, to string) error {
	return replaceTranscriptFileWith(from, to, posixRenameTranscript)
}

func replaceTranscriptFileWith(from, to string, posix func(string, string) error) error {
	err := posix(from, to)
	if err == nil || isPruneReplaceBusy(err) {
		return err
	}
	return os.Rename(from, to)
}

// transcriptRenameInfo mirrors FILE_RENAME_INFO with Flags (FileRenameInfoEx), followed by the UTF-16 destination.
type transcriptRenameInfo struct {
	Flags          uint32
	RootDirectory  windows.Handle
	FileNameLength uint32
	FileName       [1]uint16
}

func posixRenameTranscript(from, to string) error {
	target, err := longTranscriptPath(to)
	if err != nil {
		return err
	}
	name, err := windows.UTF16FromString(target)
	if err != nil {
		return err
	}
	source, err := longTranscriptPath(from)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.DELETE|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	defer windows.CloseHandle(h)
	n := len(name) * 2 // bytes including terminating NUL
	size := max(int(unsafe.Offsetof(transcriptRenameInfo{}.FileName))+n, int(unsafe.Sizeof(transcriptRenameInfo{})))
	buf := make([]uint64, (size+7)/8) // aligned for transcriptRenameInfo
	info := (*transcriptRenameInfo)(unsafe.Pointer(&buf[0]))
	info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	info.FileNameLength = uint32(n - 2)
	copy(unsafe.Slice(&info.FileName[0], len(name)), name)
	if err := windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, (*byte)(unsafe.Pointer(info)), uint32(size)); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// longTranscriptPath makes path absolute and adds the \\?\ prefix for paths approaching MAX_PATH (including UNC).
func longTranscriptPath(path string) (string, error) {
	name, err := filepath.Abs(path)
	if err != nil || len(name) < 248 || strings.HasPrefix(name, `\\?\`) || strings.HasPrefix(name, `\\.\`) {
		return name, err
	}
	if strings.HasPrefix(name, `\\`) {
		return `\\?\UNC\` + name[2:], nil
	}
	return `\\?\` + name, nil
}

func isPruneReplaceBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
