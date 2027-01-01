package httpauth

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// adminUploadPath is where the browser uploads a package (its body is not JSON); legacyAdminUploadPath before #1844.
const (
	adminUploadPath       = "/api/v1/admin/extensions/upload"
	legacyAdminUploadPath = "/api/v1/admin/plugins/upload"
)

func HasForwardingHeaders(r *http.Request) bool {
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Real-Ip", "Via", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Forwarded-Server", "X-Forwarded-Prefix"} {
		if len(r.Header.Values(name)) != 0 {
			return true
		}
	}
	return false
}

type AdminIngress = adminIngress
type adminIngress struct {
	Public func(*http.Request) bool
	DR     *DRRuntime
	Begin  func() bool
	End    func()
}

// Gate protects both API and page traffic. Outside the configured scope, fall
// through to the ordinary app without revealing the presence of the admin UI.
func (a *Admin) Gate(open *http.ServeMux, signedIn, api, web, page http.Handler, d AdminIngress) (http.Handler, http.Handler) {
	adminAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if HasForwardingHeaders(r) {
			http.NotFound(w, r)
			return
		}
		if !a.InScope(r) {
			api.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// A password must not cross the internet in the clear, whichever scope let the source in.
		if r.TLS == nil && d.Public(r) {
			writeErrCode(w, http.StatusForbidden, "tls_required", errors.New("the admin UI needs TLS from outside the LAN"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if d.DR.Quarantined() && !AllowedAdminWriteDuringDR(r.URL.Path) {
				writeErrCode(w, http.StatusServiceUnavailable, d.DR.ErrorCode(), errors.New("hub is in DR quarantine safe mode"))
				return
			}
			if code, err := AdminWriteCheck(r); err != nil {
				writeErrCode(w, http.StatusForbidden, code, err)
				return
			}
			// The admin pages write settings and trusts: a snapshot must not see
			// them, and the write is repeated after the update.
			if !d.Begin() {
				writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_quiesced"))
				return
			}
			defer d.End()
		}
		if _, pattern := open.Handler(r); pattern != "" {
			open.ServeHTTP(w, r)
			return
		}
		s, ok := a.Session(w, r)
		if !ok {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Persona-CSRF")), []byte(s.CSRF)) != 1 {
			writeErrCode(w, http.StatusForbidden, "csrf", errors.New("missing or stale X-Persona-CSRF"))
			return
		}
		signedIn.ServeHTTP(w, r)
	})
	return adminAPI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !adminPath(r.URL.Path) {
			web.ServeHTTP(w, r)
			return
		}
		if HasForwardingHeaders(r) {
			http.NotFound(w, r)
			return
		}
		if !a.InScope(r) {
			// What a hub without an admin UI answers for a path it does not have: the web client's own page.
			r2 := r.Clone(r.Context())
			r2.URL.Path, r2.URL.RawPath = "/", ""
			web.ServeHTTP(w, r2)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// adminPath is /admin or anything under it, in any letter case (a case-insensitive file system would serve
// /ADMIN/index.html from the web directory otherwise).
func adminPath(p string) bool {
	p = strings.ToLower(path.Clean("/" + p))
	return p == "/admin" || strings.HasPrefix(p, "/admin/")
}

// AdminWriteCheck refuses writes a browser would only send for another site: JSON only (a cross-site form cannot
// send it without a preflight, which nothing here answers; a plugin upload is application/octet-stream, which needs
// one too), same-origin fetch metadata, an Origin of this host.
func AdminWriteCheck(r *http.Request) (string, error) {
	p := path.Clean(r.URL.Path)
	upload := r.Method == http.MethodPost && (p == adminUploadPath || p == legacyAdminUploadPath)
	return WriteCheck(r, upload)
}
