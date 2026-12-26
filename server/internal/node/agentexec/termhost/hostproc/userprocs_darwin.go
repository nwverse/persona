//go:build darwin

package hostproc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"strconv"

	"github.com/nwverse/persona/server/internal/procinfo"
	"golang.org/x/sys/unix"
)

// ReadProcArgv is ReadProcArgvChecked's map.
func ReadProcArgv(root string, uid uint32) map[int][]string {
	out, _ := ReadProcArgvChecked(root, uid)
	return out
}

// ReadProcArgvChecked is macOS's walk of the user's processes via kern.proc.uid and kern.procargs2.
func ReadProcArgvChecked(_ string, uid uint32) (map[int][]string, bool) {
	return procinfo.UserArgv(uid, darwinProcArgv)
}

func darwinProcArgv(pid int) ([]string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	return parseDarwinArgv(data)
}

func parseDarwinArgv(data []byte) ([]string, error) {
	invalid := errors.New("incomplete process arguments")
	if len(data) < 4 {
		return nil, invalid
	}
	argc := int(binary.NativeEndian.Uint32(data[:4]))
	if argc < 1 || argc > len(data)-4 {
		return nil, invalid
	}
	data = data[4:]
	end := bytes.IndexByte(data, 0)
	if end < 1 {
		return nil, invalid
	}
	data = bytes.TrimLeft(data[end:], "\x00")
	args := make([]string, 0, argc)
	for range argc {
		end = bytes.IndexByte(data, 0)
		if end < 0 {
			return nil, invalid
		}
		args = append(args, string(data[:end]))
		data = data[end+1:]
	}
	return args, nil
}

// ReadProcEnviron is pid's environment, NAME=value strings each ending in a NUL as Linux's
// /proc/<pid>/environ holds them (ProcargsEnviron), and fs.ErrNotExist when the process has exited.
func ReadProcEnviron(pid int) (string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		if !procinfo.MayBeLive(pid) {
			return "", fs.ErrNotExist
		}
		return "", &fs.PathError{Op: "read environment", Path: "pid " + strconv.Itoa(pid), Err: err}
	}
	return procargsEnviron(data)
}
