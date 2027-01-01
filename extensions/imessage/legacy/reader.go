// Package legacy serves the five read-only connector RPCs for Managers that
// can still run without a leased Messages package.
package legacy

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
)

var localReader = sync.OnceValues(imessage.NewLocalReader)

// ServeLocal uses the extension's original reader protocol. Leased programs
// have their own entry point and continue to enforce ServePackaged's scope.
func ServeLocal(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if runtime.GOOS != "darwin" {
		return imessage.Serve(ctx, nil, false, method, params)
	}
	r, err := localReader()
	if err != nil {
		return nil, err
	}
	return imessage.Serve(ctx, r, true, method, params)
}
