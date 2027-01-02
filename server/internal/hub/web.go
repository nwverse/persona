package hub

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/webasset"
)

// webDist is the web client built into a published personad (scripts/release/publish.sh copies web/dist here before building);
// in other builds only the placeholder is there. Its hashed assets and its third-party-licenses.txt are kept gzipped
// (webasset.Precompress, run by the build after the copy): name.gz instead of name.
//
//go:embed all:webdist
var webDist embed.FS

// webApp serves the built-in web client from <data dir>/web and falls back to the embedded copy. All file selection,
// cache, compression and fallback policy is webasset's; the root only supplies the embedded FS, gzip negotiation and
// the already-resolved sign-in identity.
func webApp(dir string, identity func(*http.Request) *indexSignInMeta) http.Handler {
	embedded, _ := fs.Sub(webDist, "webdist")
	return webFrom(dir, embedded, identity)
}

func webFrom(dir string, embedded fs.FS, identity func(*http.Request) *indexSignInMeta) http.Handler {
	opt := webasset.Options{GzipWanted: gzipWanted, BrotliWanted: brotliWanted}
	if identity != nil {
		opt.Identity = func(r *http.Request, body []byte) []byte {
			return personas.InjectSignInIdentity(body, identity(r))
		}
	}
	return webasset.New(dir, embedded, opt)
}
