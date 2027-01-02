package textlookup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// Timeout bounds one call to the dictionary: the apps wait on a tap.
	Timeout = 3 * time.Second
	// WordsMost is how many saved words one answer carries.
	WordsMost = 5000

	textLookupLetters     = `A-Za-z\x{00C0}-\x{00D6}\x{00D8}-\x{00F6}\x{00F8}-\x{024F}`
	textLookupWordMost    = 64
	textLookupUnavailable = "text_lookup_unavailable"

	stateMethod  = "text_lookup.state"
	lookupMethod = "text_lookup.lookup"
	saveMethod   = "text_lookup.save"
	removeMethod = "text_lookup.remove"
)

var textLookupWord = lazyre.New(`^[` + textLookupLetters + `]+(?:['-][` + textLookupLetters + `]+)*$`)

// Provider is the active text_lookup dictionary the apps ask.
type Provider struct {
	extension    string
	contribution string
	name         string
	call         func(ctx context.Context, method string, params, out any) error
}

// NewProvider builds an immutable text_lookup Provider.
func NewProvider(
	extensionID, contribution, name string,
	call func(ctx context.Context, method string, params, out any) error,
) Provider {
	return Provider{extension: extensionID, contribution: contribution, name: name, call: call}
}

// Service serves the text_lookup app routes.
type Service struct {
	activeFn    func() (Provider, bool)
	requestLang func(*http.Request) string
	onChanged   func()
	logFn       func(string, ...any)
}

// New constructs a text_lookup Service.
func New(
	active func() (Provider, bool),
	requestLang func(*http.Request) string,
	onChanged func(),
	logf func(string, ...any),
) *Service {
	return &Service{activeFn: active, requestLang: requestLang, onChanged: onChanged, logFn: logf}
}

// RegisterRoutes mounts the text-lookup routes on api.
func (s *Service) RegisterRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/text-lookup", s.getState)
	api.HandleFunc("POST /api/v1/text-lookup/lookup", s.postLookup)
	api.HandleFunc("POST /api/v1/text-lookup/words", s.postWord)
	api.HandleFunc("DELETE /api/v1/text-lookup/words/{word}", s.deleteWord)
}

// Touched reports whether a registry change affects any text_lookup contribution.
func Touched(old *extension.Extension, id string, reg *extension.Registry) bool {
	has := func(p *extension.Extension) bool {
		return p != nil && p.Full != nil && len(p.Full.Items("text_lookup")) > 0
	}
	if reg == nil {
		return has(old)
	}
	return has(old) || has(reg.Get(id))
}

type stateResponse struct {
	Available      bool     `json:"available"`
	Extension      string   `json:"extension,omitempty"`
	Contribution   string   `json:"contribution,omitempty"`
	Name           string   `json:"name,omitempty"`
	UnderlineSaved bool     `json:"underline_saved"`
	Words          []string `json:"words"`
}

type lookupBody struct {
	Word    string `json:"word"`
	Context string `json:"context"`
	Source  string `json:"source"`
}

func parseLookupBody(b lookupBody) (word, around string, ok bool) {
	word = strings.TrimSpace(b.Word)
	if utf8.RuneCountInString(word) > textLookupWordMost || !textLookupWord.MatchString(word) {
		return "", "", false
	}
	around = strings.TrimSpace(b.Context)
	if utf8.RuneCountInString(around) > 500 {
		around = string([]rune(around)[:500])
	}
	return word, around, true
}

func (s *Service) active() (Provider, bool) {
	if s.activeFn == nil {
		return Provider{}, false
	}
	return s.activeFn()
}

func (s *Service) logf(format string, args ...any) {
	if s.logFn != nil {
		s.logFn(format, args...)
	}
}

func (s *Service) getState(w http.ResponseWriter, r *http.Request) {
	empty := stateResponse{Words: []string{}}
	p, ok := s.active()
	if !ok {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), Timeout)
	defer cancel()
	var res wire.TextLookupStateResult
	if err := p.call(ctx, stateMethod, wire.TextLookupStateParams{Contribution: p.contribution}, &res); err != nil {
		s.logf("plugin %s: text_lookup.state %s: %v", p.extension, p.contribution, err)
		writeJSON(w, http.StatusOK, empty)
		return
	}
	words := res.Words
	if words == nil {
		words = []string{}
	}
	if len(words) > WordsMost {
		words = words[:WordsMost]
	}
	writeJSON(w, http.StatusOK, stateResponse{
		Available:      true,
		Extension:      p.extension,
		Contribution:   p.contribution,
		Name:           p.name,
		UnderlineSaved: res.UnderlineSaved,
		Words:          words,
	})
}

func (s *Service) postLookup(w http.ResponseWriter, r *http.Request) {
	var b lookupBody
	if status, code, err := decodeBody(r, &b, 8<<10); err != nil {
		writeErr(w, status, code, err.Error())
		return
	}
	word, around, ok := parseLookupBody(b)
	if !ok {
		writeErr(w, http.StatusBadRequest, "", "word: letters, an apostrophe or a hyphen, 1 to 64")
		return
	}
	p, ready := s.active()
	if !ready {
		writeErr(w, http.StatusNotFound, textLookupUnavailable, "no dictionary is available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), Timeout)
	defer cancel()
	lang := ""
	if s.requestLang != nil {
		lang = s.requestLang(r)
	}
	var res wire.TextLookupLookupResult
	err := p.call(ctx, lookupMethod, wire.TextLookupLookupParams{
		Contribution: p.contribution, Word: word, Context: around, Lang: "en", UILang: lang,
	}, &res)
	if err != nil {
		s.logf("plugin %s: text_lookup.lookup %s: %v", p.extension, p.contribution, err)
		writeErr(w, http.StatusNotFound, textLookupUnavailable, "no dictionary is available")
		return
	}
	if res.Senses == nil {
		res.Senses = []wire.TextLookupSense{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) postWord(w http.ResponseWriter, r *http.Request) {
	s.changeWord(w, r, true)
}

func (s *Service) deleteWord(w http.ResponseWriter, r *http.Request) {
	s.changeWord(w, r, false)
}

func (s *Service) changeWord(w http.ResponseWriter, r *http.Request, save bool) {
	var b lookupBody
	if save {
		if status, code, err := decodeBody(r, &b, 8<<10); err != nil {
			writeErr(w, status, code, err.Error())
			return
		}
	} else {
		b.Word = r.PathValue("word")
	}
	word, around, ok := parseLookupBody(b)
	if !ok {
		writeErr(w, http.StatusBadRequest, "", "word: letters, an apostrophe or a hyphen, 1 to 64")
		return
	}
	p, ready := s.active()
	if !ready {
		writeErr(w, http.StatusNotFound, textLookupUnavailable, "no dictionary is available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), Timeout)
	defer cancel()
	var res wire.TextLookupSavedResult
	var err error
	if save {
		err = p.call(ctx, saveMethod, wire.TextLookupSaveParams{
			Contribution: p.contribution, Word: word, Context: around, Source: b.Source,
		}, &res)
	} else {
		err = p.call(ctx, removeMethod, wire.TextLookupRemoveParams{Contribution: p.contribution, Word: word}, &res)
	}
	if err != nil {
		s.logf("plugin %s: text_lookup %s: %v", p.extension, p.contribution, err)
		writeErr(w, http.StatusNotFound, textLookupUnavailable, "no dictionary is available")
		return
	}
	if s.onChanged != nil {
		s.onChanged()
	}
	writeJSON(w, http.StatusOK, res)
}

func decodeBody(r *http.Request, out any, limit int64) (int, string, error) {
	if r.Body == nil {
		return http.StatusBadRequest, "", errors.New("a JSON body with word")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return http.StatusBadRequest, "", errors.New("a JSON body with word")
	}
	if int64(len(raw)) > limit {
		return http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New("request body too large")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return http.StatusBadRequest, "", errors.New("a JSON body with word")
	}
	return 0, "", nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	body := map[string]string{"error": msg}
	if code != "" {
		body["code"] = code
	}
	writeJSON(w, status, body)
}
