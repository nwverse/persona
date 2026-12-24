//go:build !unix

package tuisubmit

import (
	"errors"
	"os"
)

func lockTUIInputs(string) (*os.File, error) {
	return nil, errors.New("interactive Claude Code input recovery requires Unix")
}

func tuiPaneProcessGone(int) bool { return false }
