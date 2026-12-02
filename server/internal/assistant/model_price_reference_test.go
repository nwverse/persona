package assistant

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A made-up list in OpenRouter's format: per-token prices as strings (one as a number), variants after a colon, -1 for
// "varies". model-x-1.5 is listed by two vendors at one price, model-z-2 by two at different prices; model-w-7 has a
// -highspeed variant priced on its own; the entries after "nothing" can't be read (a price that is an object, an id that
// is a number, an entry that is a string).
const referencePriceFixture = `{"data":[
 {"id":"vendor-a/model-x-1.5","pricing":{"prompt":"0.000002","completion":"0.00001","input_cache_read":"0.0000002","input_cache_write":"0.0000025"}},
 {"id":"vendor-a/model-x-1.5:free","pricing":{"prompt":"0","completion":"0"}},
 {"id":"vendor-a/model-x-1.5:batch","pricing":{"prompt":"0.000001","completion":"0.000005"}},
 {"id":"vendor-c/model-x-1.5","pricing":{"prompt":"0.000002","completion":"0.00001","input_cache_read":"0.0000002","input_cache_write":"0.0000025"}},
 {"id":"vendor-b/fast-4.1-flash-1017","pricing":{"prompt":0.00000015,"completion":"0.0000006"}},
 {"id":"vendor-b/varies","pricing":{"prompt":"-1","completion":"-1"}},
 {"id":"vendor-b/half","pricing":{"prompt":"0.000001"}},
 {"id":"vendor-b/nothing","pricing":{"prompt":"0","completion":"0"}},
 {"id":"vendor-b/broken","pricing":{"prompt":{"usd":1},"completion":"0.000001"}},
 {"id":42,"pricing":{"prompt":"0.000001","completion":"0.000001"}},
 "not an entry",
 {"id":"vendor-e/model-z-2","pricing":{"prompt":"0.000001","completion":"0.000002"}},
 {"id":"vendor-f/model-z-2","pricing":{"prompt":"0.000003","completion":"0.000004"}},
 {"id":"vendor-d/model-y-20250101","pricing":{"prompt":"0.000003","completion":"0.000015"}},
 {"id":"vendor-g/model-w-7","pricing":{"prompt":"0.000001","completion":"0.000004"}},
 {"id":"vendor-g/model-w-7-highspeed","pricing":{"prompt":"0.000002","completion":"0.000008"}},
 {"id":"anthropic/claude-opus-5.5","pricing":{"prompt":"0.000099","completion":"0.000099"}},
 {"id":"anthropic/claude-haiku-5.5","pricing":{"prompt":"0.000001","completion":"0.000005"}}
]}`

// referencePriceFixtureModels is how many models the fixture prices.
const referencePriceFixtureModels = 7

func referencePriceList(t *testing.T) map[string]proto.ModelPrice {
	t.Helper()
	prices, err := parseReferencePrices(strings.NewReader(referencePriceFixture))
	if err != nil {
		t.Fatal(err)
	}
	return prices
}

func TestParseReferencePrices(t *testing.T) {
	prices := referencePriceList(t)
	if len(prices) != referencePriceFixtureModels {
		t.Fatalf("%d models: %+v", len(prices), prices)
	}
	p, ok := prices["model-x-1-5"]
	if !ok || p.Input != 2 || p.Output != 10 || p.CacheRead == nil || *p.CacheRead != 0.2 || p.CacheWrite == nil || *p.CacheWrite != 2.5 ||
		p.CacheWrite1h != nil || p.Source != proto.PriceSourceOpenRouter {
		t.Fatalf("model-x-1-5, listed by two vendors at one price and never a variant's: %+v", p)
	}
	if got := prices["fast-4-1-flash-1017"]; got.Input != 0.15 || got.Output != 0.6 || got.CacheRead != nil {
		t.Fatalf("per-token prices (a number too) are per million, a cache price the list leaves out is unknown: %+v", got)
	}
	for _, key := range []string{"varies", "half", "nothing", "broken", "model-x-1-5:free", "model-x-1-5:batch", "model-z-2"} {
		if p, ok := prices[key]; ok {
			t.Errorf("%s: %+v, want none (no price, half a price, nothing, an unreadable price, a variant or two prices)", key, p)
		}
	}
	if _, ok := prices["model-y"]; !ok {
		t.Error("the list's date stamp is dropped from its key too")
	}
	for _, page := range []string{"<html>", `{"data":{}}`} {
		if _, err := parseReferencePrices(strings.NewReader(page)); err == nil {
			t.Errorf("%s: a page that is not the list", page)
		}
	}
}

func TestReferencePriceMatching(t *testing.T) {
	var r referencePrices
	if p := r.price("model-x-1.5"); p != nil {
		t.Fatalf("no list, no price: %+v", p)
	}
	r.set(referencePriceList(t))
	for id, want := range map[string]float64{
		"model-x-1.5":                  10,
		"MODEL-X-1.5":                  10,
		"gateway/model-x-1-5":          10, // a vendor path and the dot / dash difference
		"gateway/vendor-a/model-x-1.5": 10,
		"model-x-1-5-20260101":         10, // a date stamp
		"model-x-1.5[1m]":              10, // the 1M mark
		"model-x-1.5-20260101[1m]":     10,
		"model-y":                      15,
		"compat/fast-4.1-flash-1017":   0.6,
		"model-w-7":                    4,
		"model-w-7-highspeed":          8, // a variant the list prices has its own price
	} {
		if p := r.price(id); p == nil || p.Output != want || p.Source != proto.PriceSourceOpenRouter {
			t.Errorf("%s: %+v, want output %v from the reference list", id, p, want)
		}
	}
	// A variant or a smaller model the list does not price has none, never its base model's: the catalog's -highspeed
	// variants cost twice their model, its -ultraspeed one ten times.
	for _, id := range []string{"model-x-1.5-highspeed", "model-x-1.5-ultraspeed", "model-x-1.5-mini", "model-x-1.5-lite", "model-x-1.5-pro",
		"model-x-1.5-air", "model-w-7-ultraspeed", "compat/fast-4.1-flash-1017-fast", "model-x-1", "model-x-1-5-6", "model-x-1-5-v2",
		"fast-4.1-flash", "model-z-2", "", "  ", "unknown"} {
		if p := r.price(id); p != nil {
			t.Errorf("%s: %+v, want none (only the same model matches)", id, p)
		}
	}
	// a caller's copy: changing it changes nothing kept
	r.price("model-x-1.5").Output = 0
	if p := r.price("model-x-1.5"); p.Output != 10 {
		t.Fatalf("the list changed: %+v", p)
	}
}

func TestListPriceTakesTheCatalogFirst(t *testing.T) {
	var ref referencePrices
	ref.set(referencePriceList(t))
	priced := proto.ModelPrice{Input: 4, Output: 20}
	// a fixed catalog: model-x-1.5 priced, model-y listed without a price on purpose (a price tiered by input size),
	// model-w-7 listed only by an earlier generation's values
	catalog := func(id string) (proto.ProviderModel, bool) {
		switch id {
		case "model-x-1.5":
			return proto.ProviderModel{ID: id, Price: &priced}, true
		case "model-y":
			return proto.ProviderModel{ID: id}, true
		case "model-w-7":
			return proto.ProviderModel{ID: id, InheritedFrom: "model-w-6"}, true
		}
		return proto.ProviderModel{}, false
	}
	if p := listPriceFrom("model-x-1.5", catalog, &ref); p == nil || p.Output != 20 || p.Source != "" {
		t.Fatalf("the catalog's exact price wins over the reference list's, unmarked: %+v", p)
	}
	if p := listPriceFrom("model-y", catalog, &ref); p != nil {
		t.Fatalf("a model the catalog lists without a price stays without one, whatever the list says: %+v", p)
	}
	if p := listPriceFrom("model-w-7", catalog, &ref); p == nil || p.Output != 4 || p.Source != proto.PriceSourceOpenRouter {
		t.Fatalf("a model the catalog knows only by an earlier generation takes the list's price: %+v", p)
	}
	if p := listPriceFrom("gateway/fast-4.1-flash-1017", catalog, &ref); p == nil || p.Output != 0.6 || p.Source != proto.PriceSourceOpenRouter {
		t.Fatalf("a model the catalog does not list takes the list's price: %+v", p)
	}
	if p := listPriceFrom("model-w-7", catalog, &referencePrices{}); p != nil {
		t.Fatalf("no list read: %+v", p)
	}
}

func TestAskLauncherModelsTakesReferencePricesAfterTheCatalog(t *testing.T) {
	s, f, _ := modelService(t)
	s.refPrices.set(referencePriceList(t))
	f.agentModels = map[string][]proto.AgentModel{"relay": {
		{ID: "opus", Resolved: "claude-opus-5-5"},
		{ID: "gateway/model-x-1.5"},
		{ID: "private-model", Price: &proto.ModelPrice{Input: 4, Output: 4}},
	}}
	res, err := s.askLauncherModels(context.Background(), "server", "relay", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Models) != 3 {
		t.Fatalf("%+v", res.Models)
	}
	if p := res.Models[0].Price; p == nil || p.Output != 20 || p.Source != "" {
		t.Fatalf("the catalog's price, unmarked: %+v", p)
	}
	if p := res.Models[1].Price; p == nil || p.Output != 10 || p.Source != proto.PriceSourceOpenRouter {
		t.Fatalf("the reference list's price, marked: %+v", p)
	}
	if p := res.Models[2].Price; p != nil {
		t.Fatalf("a price from neither list does not survive: %+v", p)
	}
}

func TestReferencePricesURL(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "manager.json")
	s := &Service{repositoryConfig: file}
	if got, err := s.referencePricesURL(); got != "" || err != nil {
		t.Fatalf("no manager.json: off, %q %v", got, err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"assistant":{"owner":"Me"}}`)
	if got, err := s.referencePricesURL(); got != "" || err != nil {
		t.Fatalf("no model_prices: off by default, %q %v", got, err)
	}
	write(`{"model_prices":{"url":" https://prices.example.com/api/v1/models "}}`)
	if got, err := s.referencePricesURL(); got != "https://prices.example.com/api/v1/models" || err != nil {
		t.Fatalf("manager.json's address: %q %v", got, err)
	}
	for _, bad := range []string{`{"model_prices":{"url":"https://user:secret@prices.example.com/models"}}`, `{"model_prices":{"url":"http://prices.example.com/models"}}`,
		`{"model_prices":{"url":"ftp://prices.example.com/models"}}`, `{"model_prices":{"url":"prices.example.com/models"}}`, `{"model_prices":"https://prices.example.com/models"}`} {
		write(bad)
		got, err := s.referencePricesURL()
		if got != "" || err == nil {
			t.Errorf("%s: %q %v, want refused", bad, got, err)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error repeats the address: %v", bad, err)
		}
	}
}

func TestReadReferencePrices(t *testing.T) {
	var auth, agent atomic.Value
	status := atomic.Int32{}
	status.Store(http.StatusOK)
	body := atomic.Value{}
	body.Store(referencePriceFixture)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		agent.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()
	r := &referencePrices{client: srv.Client()}
	address := srv.URL + "/api/v1/models?key=secret"
	n, err := r.read(context.Background(), address)
	if err != nil || n != referencePriceFixtureModels {
		t.Fatalf("%d %v", n, err)
	}
	if auth.Load() != "" || !strings.HasPrefix(agent.Load().(string), "Persona/") {
		t.Fatalf("asked with credentials %q or without Persona's user agent %q", auth.Load(), agent.Load())
	}
	if p := r.price("model-x-1.5"); p == nil || p.Output != 10 {
		t.Fatalf("kept: %+v", p)
	}
	// a read that fails keeps the list read before, and says the host, never the address
	status.Store(http.StatusBadGateway)
	if _, err := r.read(context.Background(), address); err == nil || !strings.Contains(err.Error(), srv.Listener.Addr().String()) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a 502: %v", err)
	}
	status.Store(http.StatusOK)
	body.Store(`{"data":[]}`)
	if _, err := r.read(context.Background(), address); err == nil {
		t.Fatal("a list that prices nothing is an error")
	}
	if p := r.price("model-x-1.5"); p == nil || p.Output != 10 {
		t.Fatalf("the earlier list is gone: %+v", p)
	}
	srv.Close()
	if _, err := r.read(context.Background(), address); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "/api/v1/models") {
		t.Fatalf("a list out of reach: %v, want an error naming the host only", err)
	}
}

func TestReadReferencePricesFollowsNoRedirectAndReadsAtMostTheCap(t *testing.T) {
	var moved atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			http.Redirect(w, r, "/moved", http.StatusFound)
		case "/moved":
			moved.Add(1)
			_, _ = w.Write([]byte(referencePriceFixture))
		case "/big":
			_, _ = w.Write([]byte(`{"data":[],"pad":"` + strings.Repeat("x", referencePricesMaxBytes) + `"}`))
		}
	}))
	defer srv.Close()
	r := &referencePrices{client: srv.Client()}
	if _, err := r.read(context.Background(), srv.URL+"/models"); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("a redirect: %v, want its answer as an error", err)
	}
	if moved.Load() != 0 || r.price("model-x-1.5") != nil {
		t.Fatalf("the redirect was followed (%d reads of where it points)", moved.Load())
	}
	r.set(referencePriceList(t))
	if _, err := r.read(context.Background(), srv.URL+"/big"); err == nil || !strings.Contains(err.Error(), "larger than 8 MiB") {
		t.Fatalf("a list over the cap: %v", err)
	}
	if p := r.price("model-x-1.5"); p == nil || p.Output != 10 {
		t.Fatalf("a list over the cap replaced the one before: %+v", p)
	}
}

func TestNextReferencePricesWait(t *testing.T) {
	retry := referencePricesRetry
	var waits []time.Duration
	for range 10 {
		var wait time.Duration
		wait, retry = nextReferencePricesWait(retry, referencePricesEvery)
		waits = append(waits, wait)
	}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute,
		320 * time.Minute, 640 * time.Minute, 12 * time.Hour, 12 * time.Hour}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("after a failed read, then each further one: %v, want %v", waits, want)
		}
	}
}

// referencePricesLoopRun runs s's loop until the test ends and closes the channel it returns when the loop returns.
func referencePricesLoopRun(t *testing.T, s *Service) (cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		s.referencePricesLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	return cancel, finished
}

func waitClosed(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the loop did not return: %s", what)
	}
}

func TestReferencePricesLoopReadsNothingUnconfigured(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"assistant":{"owner":"Me"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var lines atomic.Int32
	s := &Service{repositoryConfig: file, logf: func(string, ...any) { lines.Add(1) }}
	_, done := referencePricesLoopRun(t, s)
	waitClosed(t, done, "with no model_prices it has nothing to read")
	if lines.Load() != 0 || s.refPrices.list.Load() != nil {
		t.Fatalf("off by default: %d log lines, list %v", lines.Load(), s.refPrices.list.Load())
	}
	if err := os.WriteFile(file, []byte(`{"model_prices":{"url":"http://prices.example.com/models?key=secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var said []string
	s.logf = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	_, done = referencePricesLoopRun(t, s)
	waitClosed(t, done, "an address that is not https is refused")
	if len(said) != 1 || !strings.Contains(said[0], "https") || strings.Contains(said[0], "secret") || s.refPrices.list.Load() != nil {
		t.Fatalf("refused once in the log, without the address: %q", said)
	}
}

func TestReferencePricesLoopRetriesSoonerThenStopsWithItsContext(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(referencePriceFixture))
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"model_prices":{"url":"`+srv.URL+`/models?key=secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 16)
	s := &Service{repositoryConfig: file, logf: func(format string, args ...any) {
		lines <- fmt.Sprintf(format, args...)
	}}
	s.refPrices.client = srv.Client()
	s.refPrices.retry = time.Millisecond
	s.refPrices.every = time.Hour
	cancel, done := referencePricesLoopRun(t, s)
	var said []string
	for len(said) < 3 {
		select {
		case line := <-lines:
			said = append(said, line)
		case <-time.After(10 * time.Second):
			t.Fatalf("the loop said only %q", said)
		}
	}
	host := srv.Listener.Addr().String()
	if !strings.HasSuffix(said[0], "trying "+host+" again in 1ms") || !strings.HasSuffix(said[1], "trying "+host+" again in 2ms") ||
		!strings.Contains(said[2], "7 models from the reference list at "+host) {
		t.Fatalf("two failed reads, sooner than every hour and twice as long the second time, then the list: %q", said)
	}
	for _, line := range said {
		if strings.Contains(line, "secret") || strings.Contains(line, "/models") {
			t.Fatalf("the log repeats the address: %q", line)
		}
	}
	if p := s.refPrices.price("model-x-1.5"); p == nil || p.Output != 10 {
		t.Fatalf("kept: %+v", p)
	}
	cancel()
	waitClosed(t, done, "its context ended")
	if hits.Load() != 3 {
		t.Fatalf("%d reads, want 3 (it waits an hour after the one that worked)", hits.Load())
	}
}
