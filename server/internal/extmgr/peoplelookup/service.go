package peoplelookup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

const (
	// PointName is the manifest contribution key and RPC namespace for people lookup.
	PointName = "people_lookup"

	methodResolve = "people_lookup.resolve"
	methodCard    = "people_lookup.card"

	maxQueriesPerBatch = 30
	maxQueryRunes      = 128
	maxRequestBytes    = 16 << 10
	maxCacheEntries    = 4096
	maxFieldsResolve   = 8
	maxFieldsCard      = 12
	maxActionsResolve  = 4
	maxActionsCard     = 6

	defaultResolveTimeout = 3 * time.Second
	defaultCardTimeout    = 4 * time.Second
	defaultPositiveTTL    = 5 * time.Minute
	defaultNegativeTTL    = 45 * time.Second
)

// Provider is one enabled, running people_lookup contribution.
type Provider struct {
	extension       string
	contribution    wire.PeopleLookupContributionID
	name            string
	prefixes        []string
	connectorSource string
	messagingSource string
	call            func(ctx context.Context, method string, params, out any) error
}

// NewProvider builds an immutable Provider descriptor for one running people_lookup contribution.
// connectorSource and messagingSource are optional /api/v1/avatars/{source}/... owners declared by the same extension.
func NewProvider(
	extensionID string,
	contribution wire.PeopleLookupContributionID,
	name string,
	prefixes []string,
	connectorSource string,
	messagingSource string,
	call func(ctx context.Context, method string, params, out any) error,
) Provider {
	return Provider{
		extension:       extensionID,
		contribution:    contribution,
		name:            name,
		prefixes:        slices.Clone(prefixes),
		connectorSource: connectorSource,
		messagingSource: messagingSource,
		call:            call,
	}
}

type stateResponse struct {
	Available             bool            `json:"available"`
	SupportsSourcelessURI bool            `json:"supports_sourceless_uri,omitempty"`
	Providers             []providerState `json:"providers"`
}

type providerState struct {
	Extension    string   `json:"extension"`
	Contribution string   `json:"contribution"`
	Name         string   `json:"name"`
	Prefixes     []string `json:"prefixes,omitempty"`
}

type resolveRequest struct {
	Queries []string `json:"queries"`
	Source  string   `json:"source,omitempty"`
}

type resolvedPerson struct {
	Query        string                    `json:"query"`
	Extension    string                    `json:"extension"`
	Contribution string                    `json:"contribution"`
	ID           string                    `json:"id"`
	Name         string                    `json:"name"`
	Handle       string                    `json:"handle,omitempty"`
	Subtitle     string                    `json:"subtitle,omitempty"`
	AvatarURL    string                    `json:"avatar_url,omitempty"`
	URL          string                    `json:"url,omitempty"`
	SourceLabel  string                    `json:"source_label"`
	CardFields   []wire.PeopleLookupField  `json:"card_fields,omitempty"`
	Actions      []wire.PeopleLookupAction `json:"actions,omitempty"`
	HasCard      bool                      `json:"has_card,omitempty"`
}

type resolveResponse struct {
	Matches []resolvedPerson `json:"matches"`
}

type cardRequest struct {
	Extension    string `json:"extension"`
	Contribution string `json:"contribution"`
	ID           string `json:"id"`
}

type cardResponse struct {
	Found        bool                      `json:"found"`
	Extension    string                    `json:"extension,omitempty"`
	Contribution string                    `json:"contribution,omitempty"`
	ID           string                    `json:"id,omitempty"`
	Name         string                    `json:"name,omitempty"`
	Handle       string                    `json:"handle,omitempty"`
	Subtitle     string                    `json:"subtitle,omitempty"`
	AvatarURL    string                    `json:"avatar_url,omitempty"`
	URL          string                    `json:"url,omitempty"`
	SourceLabel  string                    `json:"source_label,omitempty"`
	CardFields   []wire.PeopleLookupField  `json:"card_fields,omitempty"`
	Actions      []wire.PeopleLookupAction `json:"actions,omitempty"`
}

type cacheEntry struct {
	person  *resolvedPerson // nil means negative cache (not found)
	expires time.Time
}

type cardCacheEntry struct {
	card    cardResponse
	expires time.Time
}

type inflightResolve struct {
	done chan struct{}
	res  *resolvedPerson
}

// Service handles people_lookup HTTP endpoints with bounded TTL caching and in-flight coalescing.
type Service struct {
	listProviders  func() []Provider
	requestLang    func(*http.Request) string
	checkFull      func(*http.Request) bool
	logFn          func(string, ...any)
	now            func() time.Time
	resolveTimeout time.Duration
	cardTimeout    time.Duration
	positiveTTL    time.Duration
	negativeTTL    time.Duration

	mu           sync.Mutex
	resolveCache map[string]cacheEntry
	cardCache    map[string]cardCacheEntry
	inflight     map[string]*inflightResolve
	cacheEpoch   uint64
}

// New constructs a Service with default timeouts and TTLs.
func New(
	providers func() []Provider,
	requestLang func(*http.Request) string,
	checkFull func(*http.Request) bool,
	logf func(string, ...any),
) *Service {
	return &Service{
		listProviders:  providers,
		requestLang:    requestLang,
		checkFull:      checkFull,
		logFn:          logf,
		now:            time.Now,
		resolveTimeout: defaultResolveTimeout,
		cardTimeout:    defaultCardTimeout,
		positiveTTL:    defaultPositiveTTL,
		negativeTTL:    defaultNegativeTTL,
		resolveCache:   map[string]cacheEntry{},
		cardCache:      map[string]cardCacheEntry{},
		inflight:       map[string]*inflightResolve{},
	}
}

// Invalidate drops all cached positive and negative entries when providers change.
func (s *Service) Invalidate() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cacheEpoch++
	clear(s.resolveCache)
	clear(s.cardCache)
	s.mu.Unlock()
}

// RegisterRoutes mounts the people-lookup app routes on api.
func (s *Service) RegisterRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/people-lookup/state", s.getState)
	api.HandleFunc("POST /api/v1/people-lookup/resolve", s.postResolve)
	api.HandleFunc("POST /api/v1/people-lookup/card", s.postCard)
}

// Touched reports whether a registry change affects any people_lookup contribution.
func Touched(old *extension.Extension, id string, reg *extension.Registry) bool {
	has := func(p *extension.Extension) bool {
		return p != nil && p.Full != nil && len(p.Full.Items(PointName)) > 0
	}
	if reg == nil {
		return has(old)
	}
	return has(old) || has(reg.Get(id))
}

func (s *Service) providers() []Provider {
	if s.listProviders == nil {
		return nil
	}
	list := slices.Clone(s.listProviders())
	// Query messaging/directory providers (which hold the user's own organization contacts)
	// before non-messaging providers (such as public connectors), keeping deterministic
	// (extension, contribution) ordering within each group.
	sort.Slice(list, func(i, j int) bool {
		iDir := list[i].messagingSource != ""
		jDir := list[j].messagingSource != ""
		if iDir != jDir {
			return iDir
		}
		if list[i].extension != list[j].extension {
			return list[i].extension < list[j].extension
		}
		return list[i].contribution < list[j].contribution
	})
	return list
}

func (s *Service) requireFull(w http.ResponseWriter, r *http.Request) bool {
	if s.checkFull != nil && !s.checkFull(r) {
		writeErr(w, http.StatusForbidden, "forbidden", "people lookup is for the user's own devices")
		return false
	}
	return true
}

func (s *Service) reqLang(r *http.Request) string {
	if s.requestLang == nil {
		return ""
	}
	return s.requestLang(r)
}

func (s *Service) logf(format string, args ...any) {
	if s.logFn != nil {
		s.logFn(format, args...)
	}
}

func (s *Service) getState(w http.ResponseWriter, r *http.Request) {
	if !s.requireFull(w, r) {
		return
	}
	list := s.providers()
	out := stateResponse{
		Available:             len(list) > 0,
		SupportsSourcelessURI: true,
		Providers:             make([]providerState, 0, len(list)),
	}
	for _, p := range list {
		out.Providers = append(out.Providers, providerState{
			Extension:    p.extension,
			Contribution: p.contribution.String(),
			Name:         cmp.Or(strings.TrimSpace(p.name), p.extension),
			Prefixes:     slices.Clone(p.prefixes),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) postResolve(w http.ResponseWriter, r *http.Request) {
	if !s.requireFull(w, r) {
		return
	}
	var req resolveRequest
	if err := decodeJSON(r, &req, maxRequestBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	queries, err := cleanQueries(req.Queries)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	allProviders := s.providers()
	if len(allProviders) == 0 || len(queries) == 0 {
		writeJSON(w, http.StatusOK, resolveResponse{Matches: []resolvedPerson{}})
		return
	}
	targetSource := strings.ToLower(strings.TrimSpace(req.Source))
	providers := filterProviders(allProviders, targetSource)
	if len(providers) == 0 {
		writeJSON(w, http.StatusOK, resolveResponse{Matches: []resolvedPerson{}})
		return
	}
	lang := s.reqLang(r)
	matches := s.resolveAcrossProviders(r.Context(), providers, queries, targetSource, lang)
	if matches == nil {
		matches = []resolvedPerson{}
	}
	writeJSON(w, http.StatusOK, resolveResponse{Matches: matches})
}

func (s *Service) postCard(w http.ResponseWriter, r *http.Request) {
	if !s.requireFull(w, r) {
		return
	}
	var req cardRequest
	if err := decodeJSON(r, &req, maxRequestBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	req.Extension = strings.TrimSpace(req.Extension)
	req.Contribution = strings.TrimSpace(req.Contribution)
	req.ID = strings.TrimSpace(req.ID)
	if req.Extension == "" || req.Contribution == "" || req.ID == "" || utf8.RuneCountInString(req.ID) > maxQueryRunes {
		writeErr(w, http.StatusBadRequest, "invalid", "extension, contribution, and id are required")
		return
	}
	var provider *Provider
	for _, p := range s.providers() {
		if p.extension == req.Extension && p.contribution.String() == req.Contribution {
			cp := p
			provider = &cp
			break
		}
	}
	if provider == nil {
		writeJSON(w, http.StatusOK, cardResponse{Found: false})
		return
	}
	lang := s.reqLang(r)
	cacheKey := providerKey(*provider) + "\x00" + lang + "\x00" + req.ID
	now := s.now()
	s.mu.Lock()
	epoch := s.cacheEpoch
	if hit, ok := s.cardCache[cacheKey]; ok && now.Before(hit.expires) {
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, hit.card)
		return
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), s.cardTimeout)
	defer cancel()
	var res wire.PeopleLookupCardResult
	err := provider.call(ctx, methodCard, wire.PeopleLookupCardParams{
		Contribution: provider.contribution,
		ID:           wire.PeopleLookupPersonID(req.ID),
		UILang:       lang,
	}, &res)
	if err != nil {
		s.logf("plugin %s: people_lookup.card %s: %v", provider.extension, provider.contribution, err)
		writeJSON(w, http.StatusOK, cardResponse{Found: false})
		return
	}
	card := sanitizeCard(*provider, req.ID, res)
	ttl := s.negativeTTL
	if card.Found {
		ttl = s.positiveTTL
	}
	s.mu.Lock()
	if s.cacheEpoch == epoch {
		pruneCardCache(s.cardCache, s.now())
		s.cardCache[cacheKey] = cardCacheEntry{card: card, expires: s.now().Add(ttl)}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, card)
}

func (s *Service) resolveAcrossProviders(ctx context.Context, providers []Provider, queries []string, targetSource, lang string) []resolvedPerson {
	found := make(map[string]resolvedPerson, len(queries))
	remaining := slices.Clone(queries)
	for _, p := range providers {
		if len(remaining) == 0 {
			break
		}
		hits := s.resolveWithProvider(ctx, p, remaining, targetSource, lang)
		var next []string
		for _, q := range remaining {
			if person, ok := hits[q]; ok {
				found[q] = person
			} else {
				next = append(next, q)
			}
		}
		remaining = next
	}
	out := make([]resolvedPerson, 0, len(found))
	for _, q := range queries {
		if person, ok := found[q]; ok {
			out = append(out, person)
		}
	}
	return out
}

// parseSourcelessPersonaURI extracts <id> from a source-less "persona://person/<id>" URI.
// Returns ("", false) for source-scoped "persona://person/<source>/<id>" URIs or any other string.
func parseSourcelessPersonaURI(q string) (string, bool) {
	if !strings.HasPrefix(strings.ToLower(q), "persona://person/") {
		return "", false
	}
	rest := q[len("persona://person/"):]
	if rest == "" || strings.ContainsRune(rest, '/') {
		return "", false
	}
	id := strings.TrimSpace(rest)
	if id == "" {
		return "", false
	}
	return id, true
}

func selectProviderPrefix(prefixes []string, targetSource string) (string, bool) {
	if len(prefixes) == 0 {
		return "", false
	}
	var first string
	for _, raw := range prefixes {
		pf := strings.TrimSpace(raw)
		if pf == "" || strings.ContainsAny(pf, "/\r\n\x00") {
			continue
		}
		if first == "" {
			first = pf
		}
		if targetSource != "" && strings.EqualFold(pf, targetSource) {
			return pf, true
		}
	}
	if first == "" {
		return "", false
	}
	return first, true
}

func validWireQuery(wq string) bool {
	return wq != "" && utf8.RuneCountInString(wq) <= maxQueryRunes && !strings.ContainsAny(wq, "\r\n\x00")
}

// providerWireQuery returns the query forwarded to p while preserving bidirectional
// rolling-upgrade compatibility across old/new clients, hubs, and extensions:
//
//   - Source-less explicit `persona://person/<id>` URIs are rewritten to the standard
//     manifest-declared `persona://person/<prefix>/<id>` form when p declares `prefixes`,
//     so pre-upgrade extensions (which expect a `<prefix>/<id>` segment) still resolve them,
//     and stripped to bare `<id>` when p declares no `prefixes`.
//   - Bare queries in an explicit `source`-scoped resolve request are similarly wrapped as
//     `persona://person/<prefix>/<id>` only when p declares `prefixes` (preferring the
//     matching `targetSource` prefix, else `p.prefixes[0]`). Providers that omit `prefixes`
//     keep receiving the bare query untouched so the hub never fabricates unsupported syntax.
//   - Unscoped bare queries stay bare so providers with global public namespaces (like GitHub)
//     can continue rejecting bare words while older clients remain unaffected on directory providers.
//
// Returns ("", false) when the rewritten query would exceed maxQueryRunes (128) or contain
// disallowed control characters so callers skip only that query for p instead of failing the batch
// against people_lookup.schema.json.
// Callers always receive their original `q` back in `resolvedPerson.Query`.
func providerWireQuery(p Provider, q, targetSource string) (string, bool) {
	var wq string
	if id, ok := parseSourcelessPersonaURI(q); ok {
		if prefix, hasPrefix := selectProviderPrefix(p.prefixes, targetSource); hasPrefix {
			wq = "persona://person/" + prefix + "/" + id
		} else {
			wq = id
		}
	} else if targetSource == "" || strings.HasPrefix(q, "@") ||
		strings.HasPrefix(strings.ToLower(q), "persona://person/") ||
		strings.ContainsRune(q, ':') {
		wq = q
	} else if prefix, hasPrefix := selectProviderPrefix(p.prefixes, targetSource); hasPrefix {
		wq = "persona://person/" + prefix + "/" + q
	} else {
		wq = q
	}
	if !validWireQuery(wq) {
		return "", false
	}
	return wq, true
}

func (s *Service) resolveWithProvider(ctx context.Context, p Provider, queries []string, targetSource, lang string) map[string]resolvedPerson {
	now := s.now()
	pKey := providerKey(p)
	out := make(map[string]resolvedPerson)
	var toFetch []string // unique wire queries sent to p
	wireByOrig := make(map[string]string, len(queries))
	waits := make(map[string]*inflightResolve)
	owned := make(map[string]*inflightResolve) // keyed by wire query
	fetchSeen := make(map[string]bool, len(queries))

	s.mu.Lock()
	epoch := s.cacheEpoch
	for _, q := range queries {
		wq, ok := providerWireQuery(p, q, targetSource)
		if !ok {
			continue
		}
		wireByOrig[q] = wq
		if fetchSeen[wq] {
			continue
		}
		ck := pKey + "\x00" + lang + "\x00" + wq
		if entry, ok := s.resolveCache[ck]; ok && now.Before(entry.expires) {
			if entry.person != nil {
				cp := *entry.person
				cp.Query = q
				out[q] = cp
			}
			continue
		}
		if call, ok := s.inflight[ck]; ok {
			waits[q] = call
			continue
		}
		call := &inflightResolve{done: make(chan struct{})}
		s.inflight[ck] = call
		owned[wq] = call
		fetchSeen[wq] = true
		toFetch = append(toFetch, wq)
	}
	s.mu.Unlock()

	if len(toFetch) > 0 {
		callCtx, cancel := context.WithTimeout(ctx, s.resolveTimeout)
		var res wire.PeopleLookupResolveResult
		err := p.call(callCtx, methodResolve, wire.PeopleLookupResolveParams{
			Contribution: p.contribution,
			Queries:      toFetch,
			UILang:       lang,
		}, &res)
		cancel()

		fetched := make(map[string]resolvedPerson, len(res.Matches))
		if err != nil {
			s.logf("plugin %s: people_lookup.resolve %s: %v", p.extension, p.contribution, err)
		} else {
			wanted := make(map[string]bool, len(toFetch))
			for _, wq := range toFetch {
				wanted[wq] = true
			}
			for _, m := range res.Matches {
				if !wanted[m.Query] {
					continue
				}
				if person, ok := sanitizeMatch(p, m); ok {
					if _, dup := fetched[m.Query]; !dup {
						fetched[m.Query] = person
					}
				}
			}
		}

		finishAt := s.now()
		s.mu.Lock()
		if err == nil && s.cacheEpoch == epoch {
			pruneResolveCache(s.resolveCache, finishAt)
		}
		for _, wq := range toFetch {
			ck := pKey + "\x00" + lang + "\x00" + wq
			call := owned[wq]
			if person, ok := fetched[wq]; ok {
				cp := person
				call.res = &cp
				if s.cacheEpoch == epoch {
					s.resolveCache[ck] = cacheEntry{person: &cp, expires: finishAt.Add(s.positiveTTL)}
				}
			} else if err == nil && s.cacheEpoch == epoch {
				s.resolveCache[ck] = cacheEntry{person: nil, expires: finishAt.Add(s.negativeTTL)}
			}
			delete(s.inflight, ck)
			close(call.done)
		}
		s.mu.Unlock()

		for _, q := range queries {
			if _, exists := out[q]; exists {
				continue
			}
			wq, ok := wireByOrig[q]
			if !ok {
				continue
			}
			if person, ok := fetched[wq]; ok {
				cp := person
				cp.Query = q
				out[q] = cp
			}
		}
	}

	for q, call := range waits {
		select {
		case <-call.done:
			if call.res != nil {
				cp := *call.res
				cp.Query = q
				out[q] = cp
			}
		case <-ctx.Done():
		}
	}
	return out
}

func providerKey(p Provider) string {
	return p.extension + "\x00" + p.contribution.String()
}

func filterProviders(providers []Provider, source string) []Provider {
	if source == "" {
		return providers
	}
	var out []Provider
	for _, p := range providers {
		if strings.EqualFold(p.extension, source) || strings.EqualFold(p.contribution.String(), source) {
			out = append(out, p)
			continue
		}
		for _, prefix := range p.prefixes {
			if strings.EqualFold(prefix, source) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

func cleanQueries(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxQueriesPerBatch {
		return nil, errors.New("at most 30 queries per request")
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		q := strings.TrimSpace(item)
		if q == "" {
			continue
		}
		if utf8.RuneCountInString(q) > maxQueryRunes || strings.ContainsAny(q, "\r\n\x00") {
			return nil, errors.New("each query must be 1 to 128 characters without control newlines")
		}
		if !seen[q] {
			seen[q] = true
			out = append(out, q)
		}
	}
	return out, nil
}

func sanitizeMatch(p Provider, m wire.PeopleLookupMatch) (resolvedPerson, bool) {
	id := strings.TrimSpace(m.ID.String())
	name := strings.TrimSpace(m.Name)
	if id == "" || name == "" {
		return resolvedPerson{}, false
	}
	return resolvedPerson{
		Query:        m.Query,
		Extension:    p.extension,
		Contribution: p.contribution.String(),
		ID:           trimRunes(id, 128),
		Name:         trimRunes(name, 120),
		Handle:       trimRunes(strings.TrimSpace(m.Handle), 120),
		Subtitle:     trimRunes(strings.TrimSpace(m.Subtitle), 160),
		AvatarURL:    proxyAvatarURL(p, m.AvatarRef, m.AvatarAccount),
		URL:          safeHTTPSURL(m.URL),
		SourceLabel:  trimRunes(cmp.Or(strings.TrimSpace(m.SourceLabel), strings.TrimSpace(p.name), p.extension), 40),
		CardFields:   sanitizeFields(m.CardFields, maxFieldsResolve),
		Actions:      sanitizeActions(m.Actions, maxActionsResolve),
		HasCard:      m.HasCard,
	}, true
}

func sanitizeCard(p Provider, fallbackID string, c wire.PeopleLookupCardResult) cardResponse {
	if !c.Found {
		return cardResponse{Found: false}
	}
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return cardResponse{Found: false}
	}
	id := cmp.Or(strings.TrimSpace(c.ID.String()), fallbackID)
	return cardResponse{
		Found:        true,
		Extension:    p.extension,
		Contribution: p.contribution.String(),
		ID:           trimRunes(id, 128),
		Name:         trimRunes(name, 120),
		Handle:       trimRunes(strings.TrimSpace(c.Handle), 120),
		Subtitle:     trimRunes(strings.TrimSpace(c.Subtitle), 160),
		AvatarURL:    proxyAvatarURL(p, c.AvatarRef, c.AvatarAccount),
		URL:          safeHTTPSURL(c.URL),
		SourceLabel:  trimRunes(cmp.Or(strings.TrimSpace(c.SourceLabel), strings.TrimSpace(p.name), p.extension), 40),
		CardFields:   sanitizeFields(c.CardFields, maxFieldsCard),
		Actions:      sanitizeActions(c.Actions, maxActionsCard),
	}
}

func proxyAvatarURL(p Provider, raw, account string) string {
	ref := strings.TrimSpace(raw)
	if ref == "" || !extwire.AvatarUsable(ref) {
		return ""
	}
	if extwire.AvatarAddress(ref) {
		if _, err := remoteimage.CheckURL(ref); err != nil {
			return ""
		}
		if p.connectorSource != "" {
			return extwire.AvatarURL(p.connectorSource, ref)
		}
		if p.messagingSource != "" {
			if path := extwire.AvatarURL(p.messagingSource, ref); path != "" {
				return path + "?messaging=1"
			}
			return ""
		}
		return extwire.AvatarURL(p.extension, ref)
	}
	if strings.HasPrefix(ref, "media/") {
		if p.messagingSource == "" || !validMessagingMediaRef(ref) {
			return ""
		}
		path := extwire.AvatarURL(p.messagingSource, ref)
		if path == "" {
			return ""
		}
		path += "?messaging=1"
		if acct := strings.TrimSpace(account); acct != "" {
			path += "&account=" + strings.ReplaceAll(url.QueryEscape(acct), "+", "%20")
		}
		return path
	}
	if p.connectorSource == "" {
		return ""
	}
	return extwire.AvatarURL(p.connectorSource, ref)
}

func validMessagingMediaRef(ref string) bool {
	if !strings.HasPrefix(ref, "media/") {
		return false
	}
	u, err := url.Parse(ref)
	if err != nil || u.Fragment != "" || strings.Contains(u.Path, "\\") {
		return false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func safeHTTPSURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func sanitizeFields(in []wire.PeopleLookupField, limit int) []wire.PeopleLookupField {
	if len(in) == 0 {
		return nil
	}
	out := make([]wire.PeopleLookupField, 0, min(len(in), limit))
	for _, f := range in {
		if len(out) >= limit {
			break
		}
		label := trimRunes(strings.TrimSpace(f.Label), 40)
		value := trimRunes(strings.TrimSpace(f.Value), 300)
		if label == "" || value == "" {
			continue
		}
		out = append(out, wire.PeopleLookupField{Label: label, Value: value})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeActions(in []wire.PeopleLookupAction, limit int) []wire.PeopleLookupAction {
	if len(in) == 0 {
		return nil
	}
	out := make([]wire.PeopleLookupAction, 0, min(len(in), limit))
	for _, a := range in {
		if len(out) >= limit {
			break
		}
		label := trimRunes(strings.TrimSpace(a.Label), 40)
		if label == "" || !a.Kind.Valid() {
			continue
		}
		clean := wire.PeopleLookupAction{Kind: a.Kind, Label: label}
		switch a.Kind {
		case wire.PeopleLookupActionKindOpenURL:
			clean.URL = safeHTTPSURL(a.URL)
			if clean.URL == "" {
				continue
			}
		case wire.PeopleLookupActionKindCopyID:
			clean.Value = trimRunes(strings.TrimSpace(a.Value), 256)
			if clean.Value == "" {
				continue
			}
		case wire.PeopleLookupActionKindOpenChat:
			clean.MessagingSource = trimRunes(strings.TrimSpace(a.MessagingSource), 64)
			clean.UserID = wire.PeopleLookupUserID(trimRunes(strings.TrimSpace(a.UserID.String()), 128))
			if clean.MessagingSource == "" || clean.UserID == "" {
				continue
			}
		default:
			continue
		}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func trimRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

func pruneResolveCache(cache map[string]cacheEntry, now time.Time) {
	if len(cache) < maxCacheEntries {
		return
	}
	for k, v := range cache {
		if !now.Before(v.expires) {
			delete(cache, k)
		}
	}
	if len(cache) >= maxCacheEntries {
		clear(cache)
	}
}

func pruneCardCache(cache map[string]cardCacheEntry, now time.Time) {
	if len(cache) < maxCacheEntries {
		return
	}
	for k, v := range cache {
		if !now.Before(v.expires) {
			delete(cache, k)
		}
	}
	if len(cache) >= maxCacheEntries {
		clear(cache)
	}
}

func decodeJSON(r *http.Request, out any, limit int64) error {
	if r.Body == nil {
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errors.New("could not read request body")
	}
	if int64(len(raw)) > limit {
		return errors.New("request body too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}
