package demo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalPagesNeedNamingNextToOutsideSites(t *testing.T) {
	policyOf := func(script string) *policy {
		s, err := ParseScript([]byte(script))
		if err != nil {
			t.Fatal(err)
		}
		return newPolicy(s)
	}
	out := policyOf(`{"steps":[{"open":"http://good.test/"}]}`)
	for _, raw := range []string{"http://127.0.0.1:8080/", "http://localhost/", "http://[::1]/", "http://2130706433/", "http://localhost.:3000/"} {
		if out.allowed(raw) {
			t.Errorf("an outside page may embed %s", raw)
		}
	}
	if p := policyOf(`{"allow":["127.0.0.1:8080","localhost"],"steps":[{"open":"http://good.test/"}]}`); !p.allowed("http://127.0.0.1:8080/x") ||
		p.allowed("http://127.0.0.1:8081/") || !p.allowed("http://localhost:3000/") {
		t.Error("named local addresses")
	}
	if p := policyOf(`{"steps":[{"open":"http://localhost:3000/"},{"open":"http://good.test/"}]}`); !p.allowed("http://localhost:3000/a") || p.allowed("http://localhost:3001/") {
		t.Error("an opened local address counts as named")
	}
}

func TestAddressesAreWrittenTheWayBrowsersDo(t *testing.T) {
	for in, want := range map[string]string{"Good.Test.": "good.test", "2130706433": "127.0.0.1", "0x7f.1": "127.0.0.1", "0300.0250.1.1": "192.168.1.1",
		"3232235777": "192.168.1.1", "127.1": "127.0.0.1", "1.2.3.4": "1.2.3.4", "999.1.1.1": "999.1.1.1", "4294967296": "4294967296", "example.com": "example.com", "[::1]": "::1"} {
		if got := plainHost(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	s, err := ParseScript([]byte(`{"steps":[{"open":"http://good.test./"},{"open":"http://3232235777/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := newPolicy(s); !p.allowed("http://good.test./") || !p.allowed("http://192.168.1.1/") {
		t.Error("the script's own addresses are refused")
	}
}

func TestOutsidePageCannotShowLocalOnes(t *testing.T) {
	needBrowser(t)
	local := site(t, map[string]string{"/{$}": "local"})
	hits := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Host != "good.test" {
			http.Error(w, "no", 502)
			return
		}
		hits++
		page(`<h1>good</h1><iframe src="`+local+`/"></iframe>`)(w, q)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	wrapper := proxyBrowser(t, proxy.URL)
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"http://good.test/"},{"pause":1}]}`, "--browser", wrapper)
	if code != exitStep || r.Error.Code != "local_not_allowed" || !strings.Contains(r.Error.Hint, strings.TrimPrefix(local, "http://")) || hits == 0 {
		t.Errorf("exit %d %+v", code, r.Error)
	}
	code, r = record(t, context.Background(), `{"scale":1,"allow":["`+strings.TrimPrefix(local, "http://")+`"],"steps":[{"open":"http://good.test./"},{"pause":1}]}`, "--browser", wrapper)
	if code != 0 && r.Error.Code != "http_status" { // the proxy does not know the dotted name; being let through is the point
		t.Errorf("exit %d %+v", code, r.Error)
	}
}

// proxyBrowser wraps the browser so that it uses a proxy on every system: on a Mac it ignores http_proxy.
func proxyBrowser(t *testing.T, proxy string) string {
	p := filepath.Join(t.TempDir(), "browser")
	os.WriteFile(p, []byte("#!/bin/sh\nexec '"+findBrowsers()[0].Path+"' --proxy-server="+proxy+" \"$@\"\n"), 0o700)
	return p
}
