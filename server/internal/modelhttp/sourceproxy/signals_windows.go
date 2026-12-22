//go:build windows

package sourceproxy

import "os"

func forwardedSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
