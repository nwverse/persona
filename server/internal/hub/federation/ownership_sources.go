package federation

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SourceMoves serializes moves of the same source. The zero value is ready to use.
type SourceMoves struct {
	mu      sync.Mutex
	sources map[string]*sourceLock
}

// sourceLock is one source's move lock, kept while a move of it runs or waits.
type sourceLock struct {
	mu    sync.Mutex
	users int
}

// lockSource holds source's move lock (one move of a source at a time) and returns its unlock, which forgets the lock
// once no move of it waits.
func (mv *SourceMoves) lockSource(source string) func() {
	mv.mu.Lock()
	if mv.sources == nil {
		mv.sources = map[string]*sourceLock{}
	}
	l := mv.sources[source]
	if l == nil {
		l = &sourceLock{}
		mv.sources[source] = l
	}
	l.users++
	mv.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		mv.mu.Lock()
		if l.users--; l.users == 0 {
			delete(mv.sources, source)
		}
		mv.mu.Unlock()
	}
}

// Bind returns the manager route operation that moves source (extwire.SourceRef: "mail:<account>") from manager from to manager to: the old one
// exports it (its secrets in plaintext, over the bus only: the hub neither keeps nor logs the bundle), the new one
// imports it (sealing them with its own key), and the old one lets it go. Both have to be connected; one move of a
// source at a time. When the new one says it has the source already (a move whose release failed, done again), the
// hub checks it has that source and goes on to the release. When the import does not answer, the hub asks the new
// one whether it has the source: yes, it goes on; no, the old one keeps it; no answer, errSourceInDoubt. When the
// release fails both have it, and the error says so: moving it again releases it.
func (mv *SourceMoves) Bind(withManagers func(func() (string, error)) (string, error), known func(context.Context, string) bool,
	caller func(string) buswire.Caller, logf func(string, ...any), errUnknownManager, errMoveOffline, errSourceInDoubt error,
) func(context.Context, string, string, string) (string, error) {
	move := func(ctx context.Context, source, from, to string) (string, error) {
		defer mv.lockSource(source)()
		if !known(ctx, from) || !known(ctx, to) {
			return "", errUnknownManager
		}
		old, next := caller(from), caller(to)
		if old == nil || next == nil {
			return "", errMoveOffline
		}
		ref, exported, err := forwardBusResult(ctx, old, next,
			extwire.SourceExportMethod, extwire.SourceImportMethod, extwire.SourceRef{Source: source})
		if !exported {
			return "", fmt.Errorf("%s: export: %w", from, err)
		}
		var coded *rpc.Error
		switch {
		case err == nil:
		case errors.As(err, &coded) && coded.Code == extwire.CodeSourceExists:
			// A move whose release failed, done again: the new one has it if it can export that very source.
			if has, sure := sourceKnownAt(ctx, next, source); !sure || !has {
				return "", fmt.Errorf("%s: import: %w", to, err)
			}
			ref.Source = source
		case errors.As(err, &coded):
			return "", fmt.Errorf("%s: import: %w", to, err) // refused: the old one keeps it
		default:
			// No answer (dropped, timed out): whether it took it decides.
			qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			has, known := sourceKnownAt(qctx, next, source)
			cancel()
			switch {
			case !known:
				return "", fmt.Errorf("%w: %v", errSourceInDoubt, err)
			case !has:
				return "", fmt.Errorf("%s: import: %w", to, err)
			}
			ref.Source = source
		}
		// The new one has it: the release is asked for even when the caller stopped waiting.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := buswire.Call(rctx, old, extwire.SourceReleaseMethod, extwire.SourceRef{Source: source}); err != nil {
			return cmp.Or(ref.Source, source), fmt.Errorf("%s has it now, but %s did not let it go: %w", to, from, err)
		}
		logf("managers: source %s moved from %s to %s", clip(source, 80), from, to)
		return cmp.Or(ref.Source, source), nil
	}
	return func(ctx context.Context, source, from, to string) (string, error) {
		return withManagers(func() (string, error) { return move(ctx, source, from, to) })
	}
}

// forwardBusResult ties the two methods to the same bundle type at compile time
// and passes the original JSON through so a newer manager's fields survive.
// exported reports which call failed. The hub clears the bundle after forwarding it.
func forwardBusResult[P, B, R any](ctx context.Context, from, to buswire.Caller,
	export buswire.Method[P, B], receive buswire.Method[B, R], params P,
) (result R, exported bool, err error) {
	bundle, err := buswire.Call(ctx, from, buswire.Method[P, json.RawMessage]{Name: export.Name}, params)
	defer clear(bundle)
	if err != nil {
		return result, false, err
	}
	result, err = buswire.Call(ctx, to, buswire.Method[json.RawMessage, R]{Name: receive.Name}, bundle)
	return result, true, err
}

// sourceKnownAt asks the target whether it has source: has, and whether it answered.
func sourceKnownAt(ctx context.Context, target buswire.Caller, source string) (has, known bool) {
	b, err := buswire.Call(ctx, target, extwire.SourceExportMethod, extwire.SourceRef{Source: source})
	clear(b.Data)
	var coded *rpc.Error
	switch {
	case err == nil && b.Source == source:
		return true, true
	case err == nil: // an answer naming no source, or another: it did not say it has this one
		return false, false
	case errors.As(err, &coded) && coded.Code == extwire.CodeNoSource:
		return false, true
	}
	return false, false
}
