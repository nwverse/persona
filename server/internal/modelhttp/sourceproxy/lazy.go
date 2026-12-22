package sourceproxy

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

type ctxSourceKey struct{}

var (
	ownerProxiesMu sync.Mutex
	ownerProxies   = map[any]*Lazy{}
)

// ForOwner returns the shared Lazy proxy handle bound to owner, creating one on first use.
func ForOwner(owner any) *Lazy {
	if owner == nil {
		return nil
	}
	ownerProxiesMu.Lock()
	defer ownerProxiesMu.Unlock()
	l := ownerProxies[owner]
	if l == nil {
		l = &Lazy{}
		ownerProxies[owner] = l
	}
	return l
}

// CloseOwner closes and unregisters the Lazy proxy handle bound to owner, if any.
func CloseOwner(owner any) {
	if owner == nil {
		return
	}
	ownerProxiesMu.Lock()
	l := ownerProxies[owner]
	delete(ownerProxies, owner)
	ownerProxiesMu.Unlock()
	if l != nil {
		l.Close()
	}
}

// Lazy owns a single loopback attribution proxy created on first use.
type Lazy struct {
	mu sync.Mutex
	p  *Proxy
}

// Get returns the shared proxy, starting one lazily on first use.
func (l *Lazy) Get() (*Proxy, error) {
	if l == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.p == nil {
		p, err := New()
		if err != nil {
			return nil, err
		}
		l.p = p
	}
	return l.p, nil
}

// Close stops the proxy if one was started.
func (l *Lazy) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	p := l.p
	l.p = nil
	l.mu.Unlock()
	if p != nil {
		_ = p.Close()
	}
}

// WithSource attaches a model attribution source to ctx.
func WithSource(ctx context.Context, src modelhttp.Source) context.Context {
	return context.WithValue(ctx, ctxSourceKey{}, src)
}

// SourceFrom returns the model attribution source stored in ctx, if any.
func SourceFrom(ctx context.Context) modelhttp.Source {
	src, _ := ctx.Value(ctxSourceKey{}).(modelhttp.Source)
	return src
}

// BackgroundSource returns a sanitized background attribution source with the normalized purpose.
func BackgroundSource(purpose string) modelhttp.Source {
	return modelhttp.Source{Role: "background", Purpose: modelhttp.NormalizePurpose(purpose)}.Safe()
}

// SourceOrBackground returns the sanitized source in ctx or a plain background source.
func SourceOrBackground(ctx context.Context) modelhttp.Source {
	if src := SourceFrom(ctx); src.Role != "" {
		return src.Safe()
	}
	return modelhttp.Source{Role: "background"}
}

// ApplyLazyMap rewrites GOOGLE_GEMINI_BASE_URL in env through l when allowlisted.
func ApplyLazyMap(l *Lazy, env map[string]string, source modelhttp.Source) (map[string]string, string, bool) {
	if l == nil || env == nil || source.Role == "" || !modelhttp.SourceAllowed(strings.TrimSpace(env["GOOGLE_GEMINI_BASE_URL"])) {
		return env, "", false
	}
	p, err := l.Get()
	if err != nil || p == nil {
		return env, "", false
	}
	return ApplyMap(p, env, source)
}

// ApplyLazyEnv rewrites GOOGLE_GEMINI_BASE_URL in env through l when allowlisted.
func ApplyLazyEnv(l *Lazy, env []string, source modelhttp.Source) ([]string, bool) {
	if l == nil || source.Role == "" || !modelhttp.SourceAllowed(strings.TrimSpace(lastEnvValue(env, "GOOGLE_GEMINI_BASE_URL"))) {
		return env, false
	}
	p, err := l.Get()
	if err != nil || p == nil {
		return env, false
	}
	out, _, ok := ApplyEnv(p, env, source)
	return out, ok
}

// PaneCommandEnv prefixes cmd with PERSONA_MODEL_SOURCE for the target shell.
func PaneCommandEnv(cmd, raw string, quote func(string) string, localEnv func(string, string, string) string, shells ...string) string {
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return "env " + ModelSourceEnv + "=" + quote(raw) + " " + cmd
		}
	}
	return localEnv(ModelSourceEnv, raw, cmd)
}
