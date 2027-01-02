//go:build !windows

package wincontrol

// platform_other.go keeps the package buildable on macOS and Linux: the Windows adapter reports unavailable and
// every operation fails closed with errUnavailable.
func newDefaultPlatform() platform { return unavailablePlatform{} }
