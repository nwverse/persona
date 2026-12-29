//go:build !windows

package desktop

import (
	"context"
	"os/exec"
)

func openPlatformSessionLink(ctx context.Context, link string) error {
	return exec.CommandContext(ctx, "/usr/bin/open", "-g", link).Run()
}
