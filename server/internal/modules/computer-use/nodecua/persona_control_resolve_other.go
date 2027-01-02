//go:build !windows

package nodecua

// persona_control_resolve_other.go keeps the Windows identity lookup symbols available on non-Windows builds; the
// macOS lookup handles pid/window resolution there and every non-Windows caller fails closed here.

func platformLookupWindowsAppByPID(int) (string, string, bool) { return "", "", false }

func platformLookupWindowsAppByWindowID(int) (string, string, bool) { return "", "", false }
