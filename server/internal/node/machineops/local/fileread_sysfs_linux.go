package local

import "golang.org/x/sys/unix"

// fileReadIsSysfs checks the open descriptor, not the pathname: sysfs can be mounted or bind-mounted anywhere.
func fileReadIsSysfs(f FileReadHandle) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return false, err
	}
	return st.Type == unix.SYSFS_MAGIC, nil
}
