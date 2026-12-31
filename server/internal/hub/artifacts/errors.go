package artifacts

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

type languageWriter struct {
	http.ResponseWriter
	language i18n.Lang
}

func (w languageWriter) Lang() i18n.Lang             { return w.language }
func (w languageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func writeErrCode(w http.ResponseWriter, r *http.Request, status int, code string, err error) {
	apierr.WriteCode(languageWriter{ResponseWriter: w, language: i18n.FromRequest(r)}, status, code, err)
}
