package browsercookies

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	sinkSites   []string
	sinkExports []proto.BrowserCookie
	sinkSitesOf []proto.BrowserCookieSite
	sinkCDP     []browsercookieswire.CDPCookie
	sinkBool    bool
)

func BenchmarkValidateExportSites(b *testing.B) {
	in := []string{"www.example.com", "api.example.org", "a.b.demo.co.uk", "shop.example.net"}
	b.ReportAllocs()
	for b.Loop() {
		out, err := ValidateExportSites(in)
		if err != nil {
			b.Fatal(err)
		}
		sinkSites = out
	}
}

func BenchmarkNormalizeClearSites(b *testing.B) {
	in := []string{"  .Example.COM ", "a.example.com", "com", "bad site", ".co.uk", "sub.demo.co.uk", "example.com."}
	b.ReportAllocs()
	for b.Loop() {
		sinkSites = NormalizeClearSites(in)
	}
}

func BenchmarkDomainMatchesClearSite(b *testing.B) {
	sites := []string{"a.example.com", "b.example.org", "demo.co.uk"}
	b.ReportAllocs()
	for b.Loop() {
		sinkBool = DomainMatchesClearSite("deep.sub.a.example.com", sites)
	}
}

func BenchmarkFilterExportCookies(b *testing.B) {
	all := make([]browsercookieswire.CDPFullCookie, 2000)
	sites := []string{"example.com", "demo.co.uk"}
	now := time.Unix(1_800_000_000, 0)
	for i := range all {
		domain := fmt.Sprintf("host%d.example.com", i%50)
		if i%7 == 0 {
			domain = fmt.Sprintf("host%d.other.org", i%50)
		}
		all[i] = browsercookieswire.CDPFullCookie{
			Name:    fmt.Sprintf("cookie%d", i),
			Value:   "value",
			Domain:  domain,
			Path:    "/",
			Expires: float64(now.Add(time.Hour).Unix()),
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sinkExports = FilterExportCookies(all, sites, now)
	}
}

func BenchmarkToCDP(b *testing.B) {
	in := make([]proto.BrowserCookie, 2000)
	for i := range in {
		in[i] = proto.BrowserCookie{
			Name:     fmt.Sprintf("cookie%d", i),
			Value:    "value",
			Domain:   fmt.Sprintf(".host%d.example.com", i%50),
			Path:     "/",
			Expires:  1_900_000_000,
			Secure:   true,
			SameSite: "lax",
		}
	}
	now := time.Unix(1_800_000_000, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, _ := ToCDP(in, now)
		sinkCDP = out
	}
}

func BenchmarkSitesOf(b *testing.B) {
	raw := make([]browsercookieswire.RawCookie, 2000)
	for i := range raw {
		raw[i] = browsercookieswire.RawCookie{
			Name:    fmt.Sprintf("cookie%d", i),
			Domain:  fmt.Sprintf(".host%d.example.com", i%50),
			Path:    "/",
			Expires: 1_800_003_600,
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sinkSitesOf = SitesOf(raw)
	}
}
