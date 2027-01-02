//go:build !linux

package linuxcontrol

// platform_other.go keeps the package buildable on macOS and Windows: the Linux adapter reports unavailable and
// every operation fails closed with errUnavailable.
func newDefaultPlatform() platform { return unavailablePlatform{} }
