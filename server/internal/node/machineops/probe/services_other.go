//go:build !unix

package probe

import (
	"errors"
	"os"
)

func openRegularInRootNoFollow(string, ...string) (*os.File, error) {
	return nil, errors.New("systemd log file open is only supported on Unix")
}
