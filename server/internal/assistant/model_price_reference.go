package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// Reference prices (docs/integrations/launchers.md "Reference prices"): a second source of the reference price a model
// list shows, for the models the built-in catalog does not list (models_catalog.go). It is OpenRouter's public model
// list, or a mirror of it (GET https://openrouter.ai/api/v1/models: `data[].id` and
// `data[].pricing.{prompt, completion, input_cache_read, input_cache_write}`, USD per token), read without
// credentials. Off unless manager.json's `model_prices.url` names it, since the manager then asks a third party; it is
// read at start and every referencePricesEvery (after a failed read sooner, from referencePricesRetry on), and the last
// list that read stays in memory. A price from it carries Source proto.PriceSourceOpenRouter. Like the catalog's it is
// display metadata, never a gateway's quote, and only the model lists use it: the catalog lookup
// (POST /api/v1/launchers/catalog) and with it every cost estimate keep the catalog's.

const (
	referencePricesEvery = 12 * time.Hour
	// referencePricesRetry is the wait after a read that failed, doubled after each further one up to
	// referencePricesEvery.
	referencePricesRetry   = 5 * time.Minute
	referencePricesTimeout = 30 * time.Second
	// referencePricesMaxBytes bounds one read: OpenRouter's whole list is a few megabytes.
	referencePricesMaxBytes = 8 << 20
)

// referencePrices is the list last read: a price key (priceKey) → that model's price per one million tokens.
type referencePrices struct {
	list atomic.Pointer[map[string]proto.ModelPrice]
	// client reads the list (tests: a TLS test server's); nil is a plain one. Either way it follows no redirect and
	// gives up after referencePricesTimeout unless it has a timeout of its own.
	client *http.Client
	// every and retry replace referencePricesEvery and referencePricesRetry where set (tests).
	every, retry time.Duration
}

func (r *referencePrices) set(prices map[string]proto.ModelPrice) { r.list.Store(&prices) }

// price is the list's price for id, nil when there is no list or it has none. Only the same model matches (priceKey):
// a variant a gateway serves another way ("-highspeed") or a smaller model ("-mini") is priced on its own or not at
// all, never at the base model's price.
func (r *referencePrices) price(id string) *proto.ModelPrice {
	prices := r.list.Load()
	if prices == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	if p, ok := (*prices)[priceKey(id)]; ok {
		return &p
	}
	return nil
}

// priceDate is a trailing date stamp ("-20251001") one side writes and the other does not.
var priceDate = lazyre.New(`-\d{8}$`)

// priceKey is what both sides of a lookup are compared by: lower case, without a vendor path ("vendor/…",
// "gateway/vendor/…"), a "[1m]" mark or a date stamp, with dots as dashes (model-5.5 and model-5-5).
func priceKey(id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(key, "/"); i >= 0 {
		key = key[i+1:]
	}
	key = strings.TrimSuffix(key, "[1m]")
	key = priceDate.ReplaceAllString(key, "")
	key = strings.TrimSuffix(key, "[1m]")
	return strings.ReplaceAll(key, ".", "-")
}

// listPrice is the reference price a model list shows for id: the built-in catalog's, else the reference list's.
func (s *Service) listPrice(id string) *proto.ModelPrice {
	return listPriceFrom(id, catalogModel, &s.refPrices)
}

// listPriceFrom is listPrice with the catalog lookup given (tests give a fixed one). An exact catalog entry decides,
// with no price too: the catalog leaves a model unpriced on purpose (a price tiered by input size has no one figure),
// so the reference list never fills it. Only a model the catalog does not list, or lists by an earlier generation's
// values alone (a price is never inherited), takes the reference list's.
func listPriceFrom(id string, catalog func(string) (proto.ProviderModel, bool), ref *referencePrices) *proto.ModelPrice {
	if c, ok := catalog(id); ok && c.InheritedFrom == "" {
		return c.Price
	}
	return ref.price(id)
}

// referencePricesURL is the list's address, manager.json's model_prices.url; "" when it names none.
func (s *Service) referencePricesURL() (string, error) {
	if s.repositoryConfig == "" {
		return "", nil
	}
	raw, err := managerconf.ReadFile(s.repositoryConfig)
	if err != nil || raw == nil {
		return "", err
	}
	var c struct {
		ModelPrices struct {
			URL string `json:"url"`
		} `json:"model_prices"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", fmt.Errorf("manager.json model_prices: %w", err)
	}
	return checkReferencePricesURL(strings.TrimSpace(c.ModelPrices.URL))
}

// checkReferencePricesURL takes an https address with a host and without credentials (the list is public). The error
// does not repeat the address, which may carry what the log should not.
func checkReferencePricesURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", errors.New("manager.json model_prices.url must be an https address without a user or password")
	}
	return u.String(), nil
}

// referencePricesLoop reads the reference list now and again until ctx ends; nothing when none is configured.
func (s *Service) referencePricesLoop(ctx context.Context) {
	address, err := s.referencePricesURL()
	if err != nil {
		s.logf("model prices: %v; no reference prices", err)
		return
	}
	if address == "" {
		return
	}
	s.refPrices.run(ctx, address, s.logf)
}

// run reads address's list now, then every r.every after a read that worked; after one that failed it tries again
// sooner, r.retry first and twice as long each time after, never longer than r.every apart. A read that fails keeps
// the list read before. The log names the list's host only.
func (r *referencePrices) run(ctx context.Context, address string, logf func(string, ...any)) {
	every, first := referencePricesEvery, referencePricesRetry
	if r.every > 0 {
		every = r.every
	}
	if r.retry > 0 {
		first = r.retry
	}
	host := referencePricesHost(address)
	retry := first
	for {
		var wait time.Duration
		n, err := r.read(ctx, address)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			wait, retry = nextReferencePricesWait(retry, every)
			logf("model prices: %v; trying %s again in %s", err, host, wait)
		} else {
			wait, retry = every, first
			logf("model prices: %d models from the reference list at %s", n, host)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// nextReferencePricesWait is the wait after a failed read, retry, and the one after the next failure: twice as long,
// at most every.
func nextReferencePricesWait(retry, every time.Duration) (wait, next time.Duration) {
	wait = min(retry, every)
	return wait, min(wait*2, every)
}

func referencePricesHost(address string) string {
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		return u.Host
	}
	return "the reference list"
}

// read reads address's list and keeps it; the number of models it prices. Its errors name the host, never the
// address.
func (r *referencePrices) read(ctx context.Context, address string) (int, error) {
	host := referencePricesHost(address)
	ctx, cancel := context.WithTimeout(ctx, referencePricesTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, errors.New("the reference list's address is not one a request can be made to")
	}
	req.Header.Set("Accept", "application/json")
	modelhttp.SetDefaultUserAgent(req.Header)
	resp, err := r.httpClient().Do(req)
	if err != nil {
		// a *url.Error repeats the whole address; what went wrong is under it
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, fmt.Errorf("reading the reference list from %s: %w", host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("the reference list at %s answered %d", host, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, referencePricesMaxBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading the reference list from %s: %w", host, err)
	}
	if len(raw) > referencePricesMaxBytes {
		return 0, fmt.Errorf("the reference list at %s is larger than %d MiB", host, referencePricesMaxBytes>>20)
	}
	prices, err := parseReferencePrices(bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	if len(prices) == 0 {
		return 0, fmt.Errorf("the reference list at %s priced no model", host)
	}
	r.set(prices)
	return len(prices), nil
}

// httpClient is r.client, or a plain one, that follows no redirect: a list that moved is not followed to wherever it
// points.
func (r *referencePrices) httpClient() *http.Client {
	c := http.Client{}
	if r.client != nil {
		c = *r.client
	}
	if c.Timeout == 0 {
		c.Timeout = referencePricesTimeout
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// parseReferencePrices reads a list in OpenRouter's format, entry by entry: one it cannot read (an id that is not a
// string, a price that is neither a number nor a string of one) is left out, not the whole list. Also left out: a
// variant of a model (`…:free`, `…:batch` and the like), which is not the model's own price; a price below zero, such
// as OpenRouter's -1 ("varies"); input and output both zero, which says nothing about what the model costs; and a key
// two entries give different prices (two vendors' models, a dated and an undated id), as neither is the one.
func parseReferencePrices(r io.Reader) (map[string]proto.ModelPrice, error) {
	var doc struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("the reference list: %w", err)
	}
	out := map[string]proto.ModelPrice{}
	split := map[string]bool{}
	for _, raw := range doc.Data {
		var m struct {
			ID      string `json:"id"`
			Pricing struct {
				Prompt     json.RawMessage `json:"prompt"`
				Completion json.RawMessage `json:"completion"`
				CacheRead  json.RawMessage `json:"input_cache_read"`
				CacheWrite json.RawMessage `json:"input_cache_write"`
			} `json:"pricing"`
		}
		if json.Unmarshal(raw, &m) != nil || strings.TrimSpace(m.ID) == "" || strings.Contains(m.ID, ":") {
			continue
		}
		in, okIn := perMillion(m.Pricing.Prompt)
		outp, okOut := perMillion(m.Pricing.Completion)
		if !okIn || !okOut || (in == 0 && outp == 0) {
			continue
		}
		p := proto.ModelPrice{Input: in, Output: outp, Source: proto.PriceSourceOpenRouter}
		if v, ok := perMillion(m.Pricing.CacheRead); ok {
			p.CacheRead = &v
		}
		if v, ok := perMillion(m.Pricing.CacheWrite); ok {
			p.CacheWrite = &v
		}
		key := priceKey(m.ID)
		if key == "" {
			continue
		}
		if had, ok := out[key]; ok && !samePrice(had, p) {
			split[key] = true
		} else if !ok {
			out[key] = p
		}
	}
	for key := range split {
		delete(out, key)
	}
	return out, nil
}

func samePrice(a, b proto.ModelPrice) bool {
	same := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a.Input == b.Input && a.Output == b.Output && same(a.CacheRead, b.CacheRead) && same(a.CacheWrite, b.CacheWrite) &&
		same(a.CacheWrite1h, b.CacheWrite1h)
}

// perMillion is a per-token USD price as the list writes it (a string, as OpenRouter does, or a number), per one
// million tokens, to a millionth of a dollar.
func perMillion(raw json.RawMessage) (float64, bool) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false
		}
		text = strings.TrimSpace(s)
	}
	if text == "" || text == "null" {
		return 0, false
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return math.Round(v*1e12) / 1e6, true
}
