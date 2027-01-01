//go:build !windows

package codexdaemon

import (
	"testing"

	"github.com/nwverse/persona/server/internal/testhome"
)

func privateTestHome(t *testing.T) string { t.Helper(); return testhome.ShortTempDir(t) }
