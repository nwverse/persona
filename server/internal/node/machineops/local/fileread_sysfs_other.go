//go:build !linux

package local

func fileReadIsSysfs(FileReadHandle) (bool, error) { return false, nil }
