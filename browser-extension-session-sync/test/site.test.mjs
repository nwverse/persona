import test from "node:test";
import assert from "node:assert/strict";
import {
  deriveSite,
  isIPv4,
  isLoopbackHost,
  isStrictDNSLabel,
  parseMatchPattern,
  patternCovers,
  permissionCovers,
  permissionOriginsForSite,
  publicSuffixOf,
  siteFromUrl,
  siteOfDomain,
} from "../lib/site.js";

test("deriveSite returns the eTLD+1 for common registrable domains", () => {
  for (const [host, site] of [
    ["example.com", "example.com"],
    ["www.example.com", "example.com"],
    ["a.b.example.co.uk", "example.co.uk"],
    ["sub.example.com.cn", "example.com.cn"],
    ["app.example.com.au", "example.com.au"],
    ["www.example.co.jp", "example.co.jp"],
    ["a.example.co.kr", "example.co.kr"],
    ["a.example.com.br", "example.com.br"],
    ["a.example.com.mx", "example.com.mx"],
    ["a.example.co.za", "example.co.za"],
    ["a.example.co.il", "example.co.il"],
    ["a.example.com.tr", "example.com.tr"],
    ["a.example.com.ua", "example.com.ua"],
    ["a.example.com.pl", "example.com.pl"],
    ["a.example.com.es", "example.com.es"],
    ["a.example.com.fr", "example.com.fr"],
    ["a.example.com.pt", "example.com.pt"],
    ["a.example.co.in", "example.co.in"],
    ["a.example.co.id", "example.co.id"],
    ["a.example.co.th", "example.co.th"],
    ["EXAMPLE.COM", "example.com"],
    ["xn--bcher-kva.example", "xn--bcher-kva.example"],
  ]) {
    const derived = deriveSite(host);
    assert.equal(derived.ok, true, host);
    assert.equal(derived.site, site, host);
    assert.equal(derived.loopback, false, host);
  }
});

test("deriveSite applies private suffixes, wildcards and exceptions like the Public Suffix List", () => {
  assert.equal(deriveSite("user.github.io").site, "user.github.io");
  assert.equal(deriveSite("app.vercel.app").site, "app.vercel.app");
  assert.equal(deriveSite("x.appspot.com").site, "x.appspot.com");
  assert.equal(deriveSite("foo.bar.ck").site, "foo.bar.ck");
  assert.equal(deriveSite("www.ck").site, "www.ck");
  assert.equal(deriveSite("x.example.ck").site, "x.example.ck");
  assert.deepEqual(deriveSite("x.kawasaki.jp"), { ok: false, error: "public_suffix" });
  assert.equal(deriveSite("a.x.kawasaki.jp").site, "a.x.kawasaki.jp");
  assert.equal(deriveSite("city.kawasaki.jp").site, "city.kawasaki.jp");
  assert.equal(publicSuffixOf("www.ck"), "ck");
  assert.equal(publicSuffixOf("a.b.ck"), "b.ck");
});

test("deriveSite refuses public suffixes that are easy to miss instead of widening scope", () => {
  assert.deepEqual(deriveSite("com.ro"), { ok: false, error: "public_suffix" });
  assert.equal(deriveSite("app.example.com.ro").site, "example.com.ro");
  assert.equal(deriveSite("a.b.example.com.ro").site, "example.com.ro");
  assert.deepEqual(deriveSite("x.futurecms.at"), { ok: false, error: "public_suffix" });
  assert.deepEqual(deriveSite("ex.futurecms.at"), { ok: false, error: "public_suffix" });
  assert.equal(deriveSite("a.x.futurecms.at").site, "a.x.futurecms.at");
  assert.deepEqual(deriveSite("x.run.app"), { ok: false, error: "public_suffix" });
  assert.deepEqual(deriveSite("mtls.run.app"), { ok: false, error: "public_suffix" });
  assert.deepEqual(deriveSite("oci.customer-oci.com"), { ok: false, error: "public_suffix" });
  assert.deepEqual(permissionOriginsForSite("com.ro"), []);
  assert.deepEqual(permissionOriginsForSite("x.run.app"), []);
  const derived = siteFromUrl("https://app.example.com.ro/inbox");
  assert.equal(derived.ok, true);
  assert.equal(derived.site, "example.com.ro");
  assert.equal(derived.origin, "https://app.example.com.ro");
});

test("deriveSite accepts explicit loopback hosts and refuses everything else fail-closed", () => {
  assert.deepEqual(deriveSite("localhost"), { ok: true, site: "localhost", host: "localhost", loopback: true });
  assert.deepEqual(deriveSite("127.0.0.1"), { ok: true, site: "127.0.0.1", host: "127.0.0.1", loopback: true });
  assert.deepEqual(deriveSite("[::1]"), { ok: true, site: "::1", host: "::1", loopback: true });
  assert.deepEqual(deriveSite("::1"), { ok: true, site: "::1", host: "::1", loopback: true });
  assert.deepEqual(deriveSite("co.uk"), { ok: false, error: "public_suffix" });
  assert.deepEqual(deriveSite("github.io"), { ok: false, error: "public_suffix" });
  assert.deepEqual(deriveSite("com"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("127.0.0.2"), { ok: false, error: "ip_not_allowed" });
  assert.deepEqual(deriveSite("8.8.8.8"), { ok: false, error: "ip_not_allowed" });
  assert.deepEqual(deriveSite("[2001:db8::1]"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("example.com."), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("bad_label.example.com"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("-bad.example.com"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("a..example.com"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite(""), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite(" example.com"), { ok: false, error: "invalid_host" });
  assert.deepEqual(deriveSite("*.example.com"), { ok: false, error: "invalid_host" });
  assert.equal(isIPv4("127.0.0.1"), true);
  assert.equal(isIPv4("127.0.0.01"), false);
  assert.equal(isIPv4("256.0.0.1"), false);
  assert.equal(isStrictDNSLabel("a"), true);
  assert.equal(isStrictDNSLabel("a-b"), true);
  assert.equal(isStrictDNSLabel("a-"), false);
  assert.equal(isLoopbackHost("LOCALHOST"), true);
});

test("siteFromUrl derives the site and canonical origin and enforces https except loopback", () => {
  assert.deepEqual(siteFromUrl("https://www.example.com/path?q=1#frag"), {
    ok: true,
    scheme: "https",
    site: "example.com",
    host: "www.example.com",
    loopback: false,
    origin: "https://www.example.com",
  });
  assert.equal(siteFromUrl("https://example.com:443/").origin, "https://example.com");
  assert.equal(siteFromUrl("https://example.com:8443/").origin, "https://example.com:8443");
  assert.equal(siteFromUrl("https://example.com:443/").site, "example.com");
  assert.deepEqual(siteFromUrl("http://localhost:3000/app"), {
    ok: true,
    scheme: "http",
    site: "localhost",
    host: "localhost",
    loopback: true,
    origin: "http://localhost:3000",
  });
  assert.equal(siteFromUrl("http://127.0.0.1:8080/").origin, "http://127.0.0.1:8080");
  assert.equal(siteFromUrl("http://127.0.0.1:80/").origin, "http://127.0.0.1");
  assert.equal(siteFromUrl("http://[::1]:8080/x").origin, "http://[::1]:8080");
  assert.equal(siteFromUrl("http://[::1]:8080/x").site, "::1");
  assert.deepEqual(siteFromUrl("http://example.com/"), { ok: false, error: "https_required" });
  assert.deepEqual(siteFromUrl("chrome://extensions"), { ok: false, error: "unsupported_scheme" });
  assert.deepEqual(siteFromUrl("file:///tmp/page.html"), { ok: false, error: "unsupported_scheme" });
  assert.deepEqual(siteFromUrl("about:blank"), { ok: false, error: "unsupported_scheme" });
  assert.deepEqual(siteFromUrl("https://user:pass@example.com/"), { ok: false, error: "invalid_host" });
  assert.deepEqual(siteFromUrl("https://example.com./"), { ok: false, error: "invalid_host" });
  assert.deepEqual(siteFromUrl("https://co.uk/"), { ok: false, error: "public_suffix" });
  assert.deepEqual(siteFromUrl(""), { ok: false, error: "unsupported_scheme" });
});

test("siteOfDomain maps cookie domains to their registrable site", () => {
  assert.equal(siteOfDomain(".example.com"), "example.com");
  assert.equal(siteOfDomain("www.example.com"), "example.com");
  assert.equal(siteOfDomain("app.example.co.uk"), "example.co.uk");
  assert.equal(siteOfDomain("localhost"), "localhost");
  assert.equal(siteOfDomain(".localhost"), "localhost");
  assert.equal(siteOfDomain("127.0.0.1"), "127.0.0.1");
  assert.equal(siteOfDomain("[::1]"), "::1");
  assert.equal(siteOfDomain("com"), "");
  assert.equal(siteOfDomain("example.com."), "");
  assert.equal(siteOfDomain(""), "");
});

test("permissionOriginsForSite requests only the eTLD+1 and its subdomains", () => {
  assert.deepEqual(permissionOriginsForSite("example.com"), [
    "https://example.com/*",
    "https://*.example.com/*",
    "http://example.com/*",
    "http://*.example.com/*",
  ]);
  assert.deepEqual(permissionOriginsForSite("localhost"), ["https://localhost/*", "http://localhost/*"]);
  assert.deepEqual(permissionOriginsForSite("127.0.0.1"), ["https://127.0.0.1/*", "http://127.0.0.1/*"]);
  assert.deepEqual(permissionOriginsForSite("::1"), ["https://[::1]/*", "http://[::1]/*"]);
  assert.deepEqual(permissionOriginsForSite("co.uk"), []);
  assert.deepEqual(permissionOriginsForSite("*.example.com"), []);
});

test("pattern matching verifies granted origins strictly", () => {
  assert.deepEqual(parseMatchPattern("https://*.example.com/*"), { scheme: "https", host: "*.example.com", path: "/*" });
  assert.equal(parseMatchPattern("https://example.com:8443/*"), null);
  assert.equal(parseMatchPattern("not-a-pattern"), null);
  assert.equal(patternCovers("https://*.example.com/*", "https://example.com/*"), true);
  assert.equal(patternCovers("https://*.example.com/*", "https://www.example.com/*"), true);
  assert.equal(patternCovers("https://*.example.com/*", "https://*.example.com/*"), true);
  assert.equal(patternCovers("https://*.example.com/*", "https://notexample.com/*"), false);
  assert.equal(patternCovers("https://example.com/*", "https://www.example.com/*"), false);
  assert.equal(patternCovers("https://example.com/*", "http://example.com/*"), false);
  assert.equal(patternCovers("*://*/*", "https://*.example.com/*"), true);
  assert.equal(patternCovers("https://*/*", "http://example.com/*"), false);
  assert.equal(patternCovers("https://example.com/private/*", "https://example.com/*"), false);
  assert.equal(patternCovers("https://example.com/private/*", "https://example.com/private/*"), true);
  const required = permissionOriginsForSite("example.com");
  assert.equal(permissionCovers(["https://*/*", "http://*/*"], required), true);
  assert.equal(permissionCovers(["https://*.example.com/*", "http://*.example.com/*"], required), true);
  assert.equal(permissionCovers(["https://*.example.com/*"], required), false);
  assert.equal(permissionCovers(["https://example.com/*"], required), false);
  assert.equal(permissionCovers([], required), false);
  assert.equal(permissionCovers(["https://*/*"], []), false);
});
