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

type privacyKey struct {
	via, program string
}

var (
	privacyReadersMu sync.Mutex
	privacyReaders   = map[privacyKey]*imessage.Reader{}
)

func readerForPrivacy(via, program string) (*imessage.Reader, error) {
	key := privacyKey{via: via, program: program}
	privacyReadersMu.Lock()
	if r, ok := privacyReaders[key]; ok {
		privacyReadersMu.Unlock()
		return r, nil
	}
	privacyReadersMu.Unlock()
	r, err := imessage.NewLocalReaderWithPrivacy(via, program)
	if err != nil {
		return nil, err
	}
	privacyReadersMu.Lock()
	if existing, ok := privacyReaders[key]; ok {
		privacyReadersMu.Unlock()
		return existing, nil
	}
	privacyReaders[key] = r
	privacyReadersMu.Unlock()
	return r, nil
}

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

// ServeLocalWithPrivacy serves the legacy in-process reader protocol using the hosting node's
// computed macOS Full Disk Access attribution instead of child-process environment variables.
func ServeLocalWithPrivacy(ctx context.Context, via, program, method string, params json.RawMessage) (any, error) {
	if runtime.GOOS != "darwin" {
		return imessage.Serve(ctx, nil, false, method, params)
	}
	r, err := readerForPrivacy(via, program)
	if err != nil {
		return nil, err
	}
	return imessage.Serve(ctx, r, true, method, params)
}
