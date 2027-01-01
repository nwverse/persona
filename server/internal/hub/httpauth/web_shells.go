package httpauth

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/webasset"
)

const (
	// WebShellHostCookie is the HTTPS host-only Web Shell cookie (__Host- requires Secure, Path=/, no Domain),
	// preventing a sibling subdomain under the same registrable domain from switching the shell via a parent-domain cookie.
	WebShellHostCookie = "__Host-persona_web_shell"
	// WebShellCookie keeps this browser's chosen Web Shell ("<extension>/<shell-id>" or "local/<id>") on plain HTTP (LAN / localhost).
	// Custom shells are only activated from the Hub origin (Settings / same-origin cookie), never via GET query parameters.
	WebShellCookie = "persona_web_shell"
	// webShellQuery is the guaranteed server-side escape hatch: "?shell=builtin" clears WebShellCookie and HTTP/SW caches.
	webShellQuery = "shell"
	// safeUIQuery also clears the shell choice and stays in the browser's URL for the built-in client's recovery mode.
	safeUIQuery = "safe_ui"
	// WebShellHeader marks every response served from a custom Web Shell extension so the built-in Service Worker never caches it.
	WebShellHeader = "X-Persona-Web-Shell"
	// webShellFetchTimeout bounds one on-demand HubWebShellBundle RPC fetch from the owning manager.
	webShellFetchTimeout = 15 * time.Second
)

type cachedWebShell struct {
	key      string
	selector string // "<extension>/<shell-id>"
	fs       fs.FS
	tags     *webasset.Tags
	close    func() error // a local shell's disk root is open for the request
}

var extWebShells = struct {
	mu    sync.Mutex
	items map[string]*cachedWebShell
}{items: map[string]*cachedWebShell{}}

// WebShells resolves a browser's selection against the reporting managers.
type WebShells = webShells
type webShells struct {
	Dir      string
	Default  func(context.Context) string
	Managers func() []string
	Report   func(string) *extwire.Report
	Call     func(context.Context, string, string, any, any) error
	Logf     func(string, ...any)
}

type CachedWebShell = cachedWebShell

func WebWithShells(builtin http.Handler, gzip func(*http.Request) bool, lookup func(ctx context.Context, ext, id string) (*cachedWebShell, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			builtin.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Cookie")

		isSW := strings.EqualFold(r.Header.Get("Service-Worker"), "script")
		q := r.URL.Query()
		hasShellQuery := q.Has(webShellQuery)
		safeUI := slices.Contains(q[safeUIQuery], "1")

		if hasShellQuery || safeUI {
			w.Header().Set("Cache-Control", "no-store")
			if isSW {
				http.NotFound(w, r)
				return
			}
			// Only a recovery value may change the cookie. Other shell values are stripped to prevent cross-site activation.
			choice := strings.TrimSpace(q.Get(webShellQuery))
			if safeUI || slices.Contains(extension.BuiltinWebShellIDs, choice) {
				clearWebShellCookies(w, r)
				// Clear HTTP & CacheStorage caches without touching localStorage credentials.
				w.Header().Set("Clear-Site-Data", `"cache"`)
			}
			if hasShellQuery {
				http.Redirect(w, r, cleanShellRedirect(r), http.StatusFound)
			} else {
				builtin.ServeHTTP(w, r)
			}
			return
		}

		// No active cookie or unknown/disabled shell falls back seamlessly to the built-in Web UI
		// (including Service-Worker: script fetches so stale cookies do not unregister the built-in worker).
		var chosen *cachedWebShell
		if lookup != nil {
			if ext, id, ok := readWebShellCookie(r); ok {
				if shell, exists := lookup(r.Context(), ext, id); exists {
					chosen = shell
				}
			}
		}
		if chosen == nil {
			builtin.ServeHTTP(w, r)
			return
		}
		if chosen.close != nil {
			defer chosen.close()
		}
		// A custom Web Shell may never register a Hub-origin Service Worker (which could intercept future navigations and
		// break the ?shell=builtin escape hatch). Returning 404 to Service-Worker: script fetches also instructs browsers
		// to unregister any previously installed built-in SW on update checks while a custom shell is actually served.
		if isSW {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		serveWebShell(w, r, chosen, builtin, gzip)
	})
}

func webShellRequestSecure(r *http.Request) bool {
	return r.TLS != nil || ForwardedHTTPS(r)
}

func clearWebShellCookies(w http.ResponseWriter, r *http.Request) {
	cPath := webShellCookiePath(r)
	secure := webShellRequestSecure(r)
	if secure || len(r.CookiesNamed(WebShellHostCookie)) > 0 {
		http.SetCookie(w, &http.Cookie{
			Name:     WebShellHostCookie,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}
	http.SetCookie(w, &http.Cookie{
		Name:     WebShellCookie,
		Value:    "",
		Path:     cPath,
		MaxAge:   -1,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	if secure && cPath != "/" {
		http.SetCookie(w, &http.Cookie{
			Name:     WebShellCookie,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

// readWebShellCookie reads the browser's Web Shell choice, accepting both raw ("ext/id") and percent-encoded ("ext%2Fid") values.
// Over HTTPS it accepts only __Host-persona_web_shell so a sibling subdomain cannot switch a built-in-UI user's shell via an
// unprefixed parent-domain cookie. Over plain HTTP it checks __Host-persona_web_shell first (for TLS proxies that omit forwarding
// headers) and otherwise reads persona_web_shell. Any duplicate entry for the active cookie name fails closed to the built-in UI.
func readWebShellCookie(r *http.Request) (ext, id string, ok bool) {
	var c *http.Cookie
	if webShellRequestSecure(r) {
		cookies := r.CookiesNamed(WebShellHostCookie)
		if len(cookies) != 1 {
			return "", "", false
		}
		c = cookies[0]
	} else if hostCookies := r.CookiesNamed(WebShellHostCookie); len(hostCookies) > 0 {
		if len(hostCookies) != 1 {
			return "", "", false
		}
		c = hostCookies[0]
	} else {
		cookies := r.CookiesNamed(WebShellCookie)
		if len(cookies) != 1 {
			return "", "", false
		}
		c = cookies[0]
	}
	raw := c.Value
	if unescaped, err := url.PathUnescape(raw); err == nil {
		raw = unescaped
	}
	if id, local := strings.CutPrefix(raw, "local/"); local {
		return "local", id, webasset.LocalShellID.MatchString(id)
	}
	ext, id, ok = extension.ParseWebShellKey(raw)
	return ext, id, ok && ext != "local"
}

func webShellCookiePath(r *http.Request) string {
	if p := webasset.ForwardedPrefix(r); p != "" {
		return p + "/"
	}
	return "/"
}

// cleanShellRedirect removes the "shell" query param and produces a strictly same-origin relative URI while
// preserving valid percent-encoded path segments such as deep-link IDs containing "%2F".
func cleanShellRedirect(r *http.Request) string {
	ep := r.URL.EscapedPath()
	lower := strings.ToLower(ep)
	if ep == "" || !strings.HasPrefix(ep, "/") || strings.Contains(ep, `\`) || strings.Contains(lower, "%5c") || hasUnsafePathSegment(ep) {
		ep = "/"
	}
	ep = "/" + strings.TrimLeft(ep, "/")
	if prefix := webasset.ForwardedPrefix(r); prefix != "" {
		ep = prefix + ep
	}
	q := r.URL.Query()
	q.Del(webShellQuery)
	if enc := q.Encode(); enc != "" {
		return ep + "?" + enc
	}
	return ep
}

func hasUnsafePathSegment(escapedPath string) bool {
	for i, seg := range strings.Split(escapedPath[1:], "/") {
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			return true
		}
		if unescaped == "." || unescaped == ".." {
			return true
		}
		// Reject a first segment that unescapes to a leading slash (e.g. "/%2f/evil.com") or any backslash/control char.
		if i == 0 && strings.HasPrefix(unescaped, "/") {
			return true
		}
		for _, ch := range unescaped {
			if ch < 0x20 || ch == 0x7f || ch == '\\' {
				return true
			}
		}
	}
	return false
}

func serveWebShell(w http.ResponseWriter, r *http.Request, shell *cachedWebShell, builtin http.Handler, gzip func(*http.Request) bool) {
	w.Header().Set(WebShellHeader, shell.selector)

	site := shell.fs
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

	// Allow custom Web Shells to share the built-in OPAQUE WASM auth assets under /pake/ without bundling Go WASM.
	if (name == "pake" || strings.HasPrefix(name, "pake/")) && !IsStaticFile(site, name) {
		builtin.ServeHTTP(w, r)
		return
	}

	file := name
	asset := strings.HasPrefix(name, "assets/")
	hidden := HasHiddenPathSegment(name)
	if name == "" || hidden || !IsStaticFile(site, name) {
		if asset {
			http.NotFound(w, r)
			return
		}
		file = "index.html"
	}

	// Custom Web Shell bundles are not required to content-hash asset filenames, so revalidate every file via ETag
	// rather than caching /assets/* as immutable across extension upgrades.
	w.Header().Set("Cache-Control", "private, no-cache")
	if path.Ext(file) == ".webmanifest" {
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if file == "index.html" {
		webasset.ServeIndex(w, r, site, true, shell.tags, webasset.Options{GzipWanted: gzip})
		return
	}

	f, err := site.Open(file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	rs, ok := f.(io.ReadSeeker)
	if err != nil || !ok || !st.Mode().IsRegular() || st.Size() > 16<<20 {
		http.NotFound(w, r)
		return
	}
	if tag, ok := shell.tags.Of(site, file); ok {
		webasset.SetETag(w, r, tag, st.Size(), file, gzip)
	}
	if ct := mime.TypeByExtension(path.Ext(file)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, path.Base(file), st.ModTime(), rs)
}

// webShellManagerOrder returns reporting managers in the exact same precedence as retainedListManagers
// (default manager first, then remaining managers sorted by ID) so discovery and serving always agree.
func (h webShells) webShellManagerOrder(ctx context.Context) []string {
	def := h.Default(ctx)
	seen := map[string]bool{}
	var rest []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if id != def {
			rest = append(rest, id)
		}
	}
	add(assistantwire.AssistantID)

	for _, id := range h.Managers() {
		add(id)
	}

	sort.Strings(rest)
	if def != "" {
		return append([]string{def}, rest...)
	}
	return rest
}

type webShellCandidate struct {
	managerID string
	ref       extwire.WebShellRef
	item      extension.WebShellItem
}

// resolveWebShellCandidates returns every manager reporting (ext, id) in default-first precedence order.
func (h webShells) resolveWebShellCandidates(ctx context.Context, ext, id string) []webShellCandidate {
	var out []webShellCandidate
	for _, mgrID := range h.webShellManagerOrder(ctx) {
		r := h.Report(mgrID)
		if r == nil {
			continue
		}
		for _, ws := range r.WebShells {
			if ws.Extension != ext || string(ws.Item.ID) != id {
				continue
			}
			out = append(out, webShellCandidate{managerID: mgrID, ref: ws, item: ws.Item})
			break
		}
	}
	return out
}

// ResolveWebShellRef locates the winning manager and descriptor for (ext, id) using default-first manager precedence.
func (h webShells) ResolveWebShellRef(ctx context.Context, ext, id string) (managerID string, ref extwire.WebShellRef, item extension.WebShellItem, ok bool) {
	cands := h.resolveWebShellCandidates(ctx, ext, id)
	if len(cands) == 0 {
		return "", extwire.WebShellRef{}, extension.WebShellItem{}, false
	}
	return cands[0].managerID, cands[0].ref, cands[0].item, true
}

func webShellCacheKey(managerID string, ref extwire.WebShellRef, shellID string) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", managerID, ref.Extension, ref.Version, shellID, ref.Digest)
}

func (h webShells) FindWebShell(ctx context.Context, ext, id string) (*cachedWebShell, bool) {
	if ext == "local" {
		if fsys, closeFS, ok := webasset.OpenLocalShell(h.Dir, id); ok {
			shell := &cachedWebShell{selector: "local/" + id, fs: fsys, tags: &webasset.Tags{}, close: closeFS}
			return shell, true
		}
		// An existing extension called "local" can still serve its shells.
		if _, _, ok := extension.ParseWebShellKey(ext + "/" + id); !ok {
			return nil, false
		}
	}
	return h.FindWebShellWithFetch(ctx, ext, id, func(callCtx context.Context, mgrID string) (extwire.WebShellBundle, error) {
		var bundle extwire.WebShellBundle
		err := h.Call(callCtx, mgrID, extwire.HubWebShellBundle, map[string]string{"extension": ext, "id": id}, &bundle)
		return bundle, err
	})
}

func (h webShells) FindWebShellWithFetch(
	ctx context.Context,
	ext, id string,
	fetch func(ctx context.Context, mgrID string) (extwire.WebShellBundle, error),
) (*cachedWebShell, bool) {
	for _, cand := range h.resolveWebShellCandidates(ctx, ext, id) {
		cacheKey := webShellCacheKey(cand.managerID, cand.ref, string(cand.item.ID))
		extWebShells.mu.Lock()
		if hit := extWebShells.items[cacheKey]; hit != nil {
			extWebShells.mu.Unlock()
			return hit, true
		}
		extWebShells.mu.Unlock()

		callCtx, cancel := context.WithTimeout(ctx, webShellFetchTimeout)
		bundle, err := fetch(callCtx, cand.managerID)
		cancel()
		if err != nil {
			// If the higher-precedence manager is offline and uncached, continue to the next manager reporting this key,
			// matching mergeList's fallback to online managers when an offline manager answers 503.
			if h.Logf != nil {
				h.Logf("web_shell %s/%s from %s fetch failed: %v", ext, id, cand.managerID, err)
			}
			continue
		}
		shell, err := BuildCachedWebShell(cacheKey, cand.managerID, bundle, cand.item)
		if err != nil {
			if h.Logf != nil {
				h.Logf("web_shell %s/%s from %s left out: %v", ext, id, cand.managerID, err)
			}
			continue
		}
		return shell, true
	}
	return nil, false
}

func BuildCachedWebShell(cacheKey, managerID string, bundle extwire.WebShellBundle, item extension.WebShellItem) (*cachedWebShell, error) {
	if _, ok := bundle.Files["index.html"]; !ok {
		return nil, fmt.Errorf("index.html missing")
	}
	var names []string
	for name := range bundle.Files {
		names = append(names, name)
	}
	slices.Sort(names)

	if cacheKey == "" {
		digest := bundle.Digest
		if digest == "" {
			digest = extension.WebShellDigest(bundle.Files)
		}
		cacheKey = fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", managerID, bundle.Extension, bundle.Version, item.ID, digest)
	}

	extWebShells.mu.Lock()
	if hit := extWebShells.items[cacheKey]; hit != nil {
		extWebShells.mu.Unlock()
		return hit, nil
	}
	extWebShells.mu.Unlock()

	mfs := webasset.BundleFiles{}
	for _, name := range names {
		clean := path.Clean(name)
		if clean == "." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "..") {
			continue
		}
		data := bundle.Files[name]
		mfs[clean] = data
	}
	shell := &cachedWebShell{
		key:      cacheKey,
		selector: extension.WebShellKey(bundle.Extension, string(item.ID)),
		fs:       mfs,
		tags:     &webasset.Tags{},
	}

	extWebShells.mu.Lock()
	if len(extWebShells.items) > 32 {
		extWebShells.items = map[string]*cachedWebShell{}
	}
	extWebShells.items[cacheKey] = shell
	extWebShells.mu.Unlock()
	return shell, nil
}

func (s *cachedWebShell) Open(name string) (fs.File, error) { return s.fs.Open(name) }
