import test from "node:test";
import assert from "node:assert/strict";
import "../lib/url-rules.js";

const rules = globalThis.PersonaUrlRules;

test("url rule matcher accepts bare domains, subdomains, paths and wildcards", () => {
  assert.ok(rules.urlMatchesRule("https://example.com/news", "example.com"));
  assert.ok(rules.urlMatchesRule("https://www.example.com/", "example.com"));
  assert.ok(rules.urlMatchesRule("http://example.com:8080/x", "example.com"));
  assert.ok(rules.urlMatchesRule("https://a.b.example.com/x", "*.example.com"));
  assert.ok(rules.urlMatchesRule("https://example.com/x", "*.example.com") === false);
  assert.ok(rules.urlMatchesRule("https://example.com/news/1", "example.com/news/*"));
  assert.equal(rules.urlMatchesRule("https://example.com/blog/1", "example.com/news/*"), false);
  assert.ok(rules.urlMatchesRule("https://shop123.example.com/", "*shop*.example.com"));
  assert.ok(rules.urlMatchesRule("https://example.com/search?q=persona", "example.com/search?q=*"));
});

test("url rule matcher is case-insensitive and ignores the hash fragment", () => {
  assert.ok(rules.urlMatchesRule("https://EXAMPLE.COM/News/1", "example.com/news/*"));
  assert.ok(rules.urlMatchesRule("https://example.com/page#selection", "example.com/page"));
  assert.ok(rules.urlMatchesRule("https://docs.example.com/guide", "https://docs.example.com/guide#install"));
  assert.ok(rules.urlMatchesRule("https://docs.example.com/guide#other", "https://docs.example.com/guide#install"));
  assert.ok(rules.urlMatchesRule("https://example.com/any", "example.com#top"));
  assert.equal(rules.compileRule("# comment line"), null);
  assert.equal(rules.urlMatchesRule("ftp://example.com/x", "example.com"), false);
  assert.equal(rules.urlMatchesRule("not a url", "example.com"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/x", "chrome://settings/*"), false);
});

test("url rule matcher normalizes root ?query rules and explicit default ports", () => {
  assert.equal(rules.urlMatchesRule("https://example.com/?q=persona", "example.com?q=*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?next=/home", "https://example.com?next=/home"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?q=other", "example.com?tab=*"), false);
  assert.equal(rules.compileRule("?q=only"), null);

  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "https://example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "https://example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "https://example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:8080/docs/a", "http://example.com:80/docs/*"), false);
  // Non-default port for a scheme stays required (http:443 does not match http:80).
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com:443/docs/a", "http://example.com:443/docs/*"), true);
});

test("parseRules splits newline text and accepts arrays", () => {
  assert.deepEqual(rules.parseRules(" a.com\n\n  b.com  \n"), ["a.com", "b.com"]);
  assert.deepEqual(rules.parseRules(["a.com", " ", "b.com"]), ["a.com", "b.com"]);
  assert.deepEqual(rules.parseRules(null), []);
});

test("blacklist mode allows ordinary pages and hides exact rule hits", () => {
  const opts = { mode: "blacklist", rules: "*.example.com/*\nnews.site.org" };
  assert.equal(rules.isSelectionButtonAllowed("https://blog.example.com/post", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://news.site.org/article/1", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.org/page", opts), true);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/", { mode: "blacklist", rules: "example.com" }), false);
});

test("whitelist mode shows the button only on matching rules", () => {
  const opts = { mode: "whitelist", rules: "docs.example.com/*" };
  assert.equal(rules.isSelectionButtonAllowed("https://docs.example.com/start", opts), true);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/start", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.org/", opts), false);
  // Empty whitelist means nowhere.
  assert.equal(rules.isSelectionButtonAllowed("https://anything.org/", { mode: "whitelist", rules: "" }), false);
});

test("connected hub origin is always blocked in either mode, including whitelist", () => {
  const hubUrl = "https://persona.mynet.work/base";
  // Blacklist default: hub blocked even with no user rules.
  assert.equal(rules.isSelectionButtonAllowed("https://persona.mynet.work/base/persona", { hubUrl, rules: "" }), false);
  // Whitelist whose wildcard would otherwise match the hub must still hide it.
  assert.equal(
    rules.isSelectionButtonAllowed("https://persona.mynet.work/x", {
      mode: "whitelist",
      rules: "*.mynet.work/*",
      hubUrl,
    }),
    false,
  );
  // A different port is a different origin and is not the hub.
  assert.equal(
    rules.isSelectionButtonAllowed("https://persona.mynet.work:8443/x", { hubUrl, rules: "" }),
    true,
  );
  // Other pages remain allowed with the hub set.
  assert.equal(
    rules.isSelectionButtonAllowed("https://article.example/news", { hubUrl, rules: "" }),
    true,
  );
});

test("host wildcard can never cross a path separator (deploy review regression)", () => {
  // Reproduced in deployment review: "*" compiled to ".*" let the wildcard swallow
  // "/path/allowed", so a foreign host ending in a matching path fooled the rule.
  const smuggled = "https://unlisted.example.net/path/allowed.example.com";
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com"), false);
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com/*"), false);
  assert.equal(
    rules.isSelectionButtonAllowed(smuggled, { mode: "whitelist", rules: "*.example.com" }),
    false,
  );
  // A path-bearing rule must still match a genuinely matching host + path.
  assert.equal(rules.urlMatchesRule("https://a.example.com/path/x", "*.example.com/path/*"), true);
  // Wildcard still spans dots for multi-level subdomains, just not slashes.
  assert.equal(rules.urlMatchesRule("https://a.b.example.com/", "*.example.com"), true);
});

test("resolveSelectionGate stays fail-closed until settings are ready", () => {
  assert.equal(rules.resolveSelectionGate({ ready: false, url: "https://anything.org/" }), false);
  assert.equal(
    rules.resolveSelectionGate({ ready: true, url: "https://anything.org/", mode: "blacklist", rules: "" }),
    true,
  );
  assert.equal(
    rules.resolveSelectionGate({ ready: true, url: "https://hub.test/x", hubUrl: "https://hub.test" }),
    false,
  );
  // Even a whitelist that would match cannot open the gate before readiness.
  assert.equal(
    rules.resolveSelectionGate({ ready: false, url: "https://d.example.com/", mode: "whitelist", rules: "*.example.com" }),
    false,
  );
});

test("appendRule/removeRule/hostRuleForUrl power one-click disable and the settings list", () => {
  assert.equal(rules.hostRuleForUrl("https://www.example.com/a?b=1"), "www.example.com");
  assert.equal(rules.hostRuleForUrl("not a url"), "");

  let text = rules.appendRule("", "example.com");
  assert.equal(text, "example.com");
  // Dedup is case-insensitive and does not duplicate.
  assert.equal(rules.appendRule(text, "EXAMPLE.com"), "example.com");
  text = rules.appendRule(text, "*.other.org/*");
  assert.equal(text, "example.com\n*.other.org/*");

  text = rules.removeRule(text, "example.com");
  assert.equal(text, "*.other.org/*");
  assert.equal(rules.removeRule(text, "missing.net"), "*.other.org/*");

  // The appended bare host actually hides that site and its subdomains.
  const blocked = rules.appendRule("", rules.hostRuleForUrl("https://news.dwork.test/x"));
  assert.equal(rules.isSelectionButtonAllowed("https://news.dwork.test/a", { rules: blocked }), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.test/a", { rules: blocked }), true);
});

test("first-party Persona page markers hide the button even on an unconfigured origin (duplicate pill regression)", () => {
  // User pairs via one loopback/host but opens the same hub over another host or
  // address: origin mismatch must not let Ask Persona duplicate Persona Web's own toolbar.
  const aliasUrl = "https://persona.lan.example:18660/persona/abc";
  const opts = { ready: true, hubUrl: "http://127.0.0.1:18660", rules: "" };
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, opts), true, "origin-only detection misses cross-host access");
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, { ...opts, appShell: true }), false);
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, { ...opts, personaMeta: true }), false);
  // Markers win even in whitelist mode with a matching wildcard.
  assert.equal(
    rules.isSelectionButtonAllowed(aliasUrl, { mode: "whitelist", rules: "persona.lan.example/*", appShell: true }),
    false,
  );
  assert.equal(rules.isPersonaSurface({ appShell: true }), true);
  assert.equal(rules.isPersonaSurface({ personaMeta: true }), true);
  assert.equal(rules.isPersonaSurface({ hubOriginMatch: true }), true);
  assert.equal(rules.isPersonaSurface({}), false);
});

test("blockedOrigins accepts multiple hub origins and non-http pages are never allowed", () => {
  assert.equal(
    rules.isSelectionButtonAllowed("https://hub-a.test/x", { blockedOrigins: ["https://hub-a.test", "https://hub-b.test"] }),
    false,
  );
  assert.equal(
    rules.isSelectionButtonAllowed("https://hub-b.test/y", { blockedOrigins: ["https://hub-a.test", "https://hub-b.test"] }),
    false,
  );
  assert.equal(rules.isSelectionButtonAllowed("chrome://extensions/", { rules: "" }), false);
  assert.equal(rules.isSelectionButtonAllowed("about:blank", { rules: "" }), false);
});

test("url rule matcher handles Unicode paths, spaces, and queries pasted from the address bar", () => {
  assert.equal(rules.urlMatchesRule("https://zh.wikipedia.org/wiki/人工智能", "zh.wikipedia.org/wiki/人工智能"), true);
  assert.equal(rules.urlMatchesRule("https://zh.wikipedia.org/wiki/%E4%BA%BA%E5%B7%A5%E6%99%BA%E8%83%BD", "zh.wikipedia.org/wiki/人工智能"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/文档/设计?q=测试&tab=1", "example.com/文档/*?q=测试*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/my docs/a", "example.com/my docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?q=a'b", "example.com?q=a'b"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/other/page", "example.com/文档/*"), false);
});

test("url rule matcher normalizes internationalized domain names (IDN) to punycode", () => {
  assert.equal(rules.urlMatchesRule("https://münchen.de/info/1", "münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://www.münchen.de/info/1", "münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://a.münchen.de/info", "*.münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://münchen.de/info", "*.münchen.de"), false);
  assert.equal(rules.urlMatchesRule("https://sub.例子.测试/路径", "*.例子.测试/路径"), true);
  assert.equal(rules.urlMatchesRule("https://例子.测试/路径", "例子。测试/路径"), true);
});

test("url rule matcher handles scheme-less and *:// explicit default ports", () => {
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:443/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "example.com:443/docs/*"), false);

  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:80/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:80/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:80/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com:8080/docs/a", "example.com:80/docs/*"), false);

  assert.equal(rules.urlMatchesRule("https://sub.example.com/x", "*://example.com:443"), true);
  assert.equal(rules.urlMatchesRule("http://sub.example.com/x", "*://example.com:443"), false);
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[::1]:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://[::1]/docs/a", "[::1]:80/docs/*"), false);
});

test("url rule matcher ignores URL userinfo credentials when matching hosts", () => {
  assert.equal(rules.urlMatchesRule("https://user:pass@example.com/admin", "example.com"), true);
  assert.equal(rules.urlMatchesRule("https://user@example.com/admin", "example.com/admin"), true);
  assert.equal(rules.isSelectionButtonAllowed("https://user@example.com/admin", { mode: "blacklist", rules: "example.com" }), false);
  assert.equal(rules.urlMatchesRule("https://example.com@evil.net/page", "example.com"), false);
});

test("url rule matcher handles :* wildcard ports, port-bounded host wildcards, and canonical IPv6 literals", () => {
  // :* matches explicit non-default ports as well as implicit/explicit default ports.
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[::1]:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://sub.example.com/x", "example.com:*"), true);
  assert.equal(rules.urlMatchesRule("https://evilexample.com/x", "example.com:*"), false);

  // Trailing host wildcards must not swallow a non-default :port when an explicit default port is pinned.
  assert.equal(rules.urlMatchesRule("https://api.example.com/docs/a", "https://api.*:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://api.example.com:8443/docs/a", "https://api.*:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://api.example.com:8080/docs/a", "http://api.*:80/docs/*"), false);

  // Expanded IPv6 host rules canonicalize to match browser URL.origin form.
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[0:0:0:0:0:0:0:1]/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]:8080/a", "[2001:0db8::0001]:8080/a"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]/docs/a", "[2001:db8::*]/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]:8080/docs/a", "http://[2001:db8::*]:80/docs/*"), false);
});

test("url rule matcher fails closed on IDN host smuggling, malformed authorities, and invalid ports", () => {
  // Backslash or userinfo in IDN hosts must never be passed to new URL() and widened into a bare domain rule.
  assert.equal(rules.compileRule("例子.测试\\admin"), null);
  assert.equal(rules.urlMatchesRule("https://sub.例子.测试/secret", "例子.测试\\admin"), false);
  assert.equal(rules.compileRule("例子.测试@evil.com"), null);
  assert.equal(rules.urlMatchesRule("https://evil.com/x", "例子.测试@evil.com"), false);
  assert.equal(rules.compileRule("*.例子\\bad.测试"), null);
  assert.equal(rules.compileRule("*.例子＠evil.测试"), null);
  assert.equal(rules.compileRule("*.例子＼bad.测试"), null);
  assert.equal(rules.compileRule("*例子.测试"), null);

  // Malformed ASCII hosts, userinfo, backslashes, whitespace, control chars, stray colons, and brackets fail closed.
  for (const bad of [
    "user@example.com/a",
    "user:pass@example.com",
    "example.com\\admin",
    "exa mple.com/a",
    "example.com\t/a",
    "example.com\nfoo",
    "example.com%2fadmin",
    ".example.com",
    "example..com",
    ".",
    "。",
    "[::1",
    "http://[::1/a",
    "http://[not-ipv6]/a",
    "http://[::1]:/a",
    "http://[::1]:abc/a",
    "http://[::1]extra/a",
    "http://[2001:db8::z*]/a",
    "https://example.com:/a",
    "https://example.com:abc/a",
    "https://example.com:65536/a",
    "https://example.com:99999/a",
    "https://example.com:999999999999999999999/a",
    "https://:443/a",
    "javascript:alert(1)",
    "about:blank",
  ]) {
    assert.equal(rules.compileRule(bad), null, `expected compileRule(${JSON.stringify(bad)}) to return null`);
  }
});

test("url rule matcher prevents IPv4 subdomain bleed and canonicalizes IPv4 and leading-zero ports", () => {
  // Bare IPv4 rules must never prepend a DNS subdomain wildcard.
  const ipv4Matcher = rules.compileRule("127.0.0.1");
  assert.ok(ipv4Matcher);
  assert.equal(ipv4Matcher.test("http://127.0.0.1/"), true);
  assert.equal(ipv4Matcher.test("https://127.0.0.1:8080/a"), true);
  assert.equal(ipv4Matcher.test("https://evil.127.0.0.1/"), false);
  assert.equal(rules.compileRule("192.168.1.10").test("https://sub.192.168.1.10/"), false);

  // Non-canonical IPv4 forms canonicalize to dotted-quad and remain subdomain-free.
  assert.equal(rules.urlMatchesRule("http://127.0.0.1/a", "127.0.0.01"), true);
  assert.equal(rules.urlMatchesRule("http://127.0.0.1/a", "127.1/a"), true);
  assert.equal(rules.compileRule("127.0.0.01").test("https://evil.127.0.0.1/"), false);
  assert.equal(rules.urlMatchesRule("http://192.168.1.10/a", "192.168.1.*"), true);

  // Leading-zero explicit ports normalize to WHATWG numeric ports (0..65535).
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "https://example.com:0443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "https://example.com:0443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:0080/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "https://example.com:08443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "https://example.com:0443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:000000000443/docs/*"), true);
  assert.equal(rules.compileRule("https://example.com:443/docs/*").test("https://example.com:443/docs/a"), true);

  // WHATWG port 0 stays matchable by bare/wildcard-port rules so blacklists cannot be bypassed.
  assert.equal(rules.urlMatchesRule("http://example.com:0/a", "example.com"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:0/a", "example.com:0/a"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:0/a", "example.com:80/a"), false);
  assert.equal(rules.isSelectionButtonAllowed("http://example.com:0/a", { mode: "blacklist", rules: "example.com" }), false);

  // Glob prefix/suffix/middle segments must never overlap.
  assert.equal(rules.urlMatchesRule("https://example.com/a", "example.com/a*a"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/aa", "example.com/a*a"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/abc", "example.com/*ab*bc"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/abbc", "example.com/*ab*bc"), true);
});

test("url rule matcher stays linear-time on adversarial multi-wildcard host and path rules (R4)", () => {
  const cases = [
    ["https://example.com/" + "a".repeat(120), "example.com/" + "*".repeat(64) + "z", false],
    ["https://example.com/" + "a".repeat(80) + "c", "example.com/" + "*a".repeat(32) + "*b", false],
    ["https://example.com/" + "a".repeat(80) + "b", "example.com/" + "*a".repeat(32) + "*b", true],
    ["https://" + "a".repeat(80) + "c.example.com/", "*a".repeat(32) + "*b.example.com", false],
    ["https://" + "a".repeat(80) + "b.example.com/", "*a".repeat(32) + "*b.example.com", true],
  ];
  const t0 = performance.now();
  for (const [url, rule, expected] of cases) {
    assert.equal(rules.urlMatchesRule(url, rule), expected, `rule=${rule.slice(0, 32)}...`);
  }
  const elapsed = performance.now() - t0;
  assert.ok(elapsed < 250, `expected linear-time matching (<250ms), took ${elapsed.toFixed(1)}ms`);
});

test("urlMatchesAnyRule parses a long URL once and avoids per-rule path lowercasing (R4)", () => {
  const longUrl = `https://target.example/${"A".repeat(100_000)}/Tail?k=END`;
  const unrelatedRules = Array.from({ length: 200 }, (_, i) => `other-${i}.example`);
  const sameHostPathRules = Array.from({ length: 100 }, (_, i) => `target.example/prefix-${i}/*`);

  const t0 = performance.now();
  assert.equal(rules.urlMatchesAnyRule(longUrl, unrelatedRules), false);
  assert.equal(rules.urlMatchesAnyRule(longUrl, [...unrelatedRules, "target.example/*/tail?k=end"]), true);
  assert.equal(rules.urlMatchesAnyRule(longUrl, sameHostPathRules), false);
  assert.equal(rules.urlMatchesAnyRule(longUrl, [...sameHostPathRules, "target.example/*?k=end"]), true);
  assert.equal(
    rules.isSelectionButtonAllowed(longUrl, { mode: "blacklist", rules: unrelatedRules }),
    true,
  );
  assert.equal(
    rules.isSelectionButtonAllowed(longUrl, { mode: "blacklist", rules: [...unrelatedRules, "target.example"] }),
    false,
  );
  const elapsed = performance.now() - t0;
  assert.ok(elapsed < 250, `expected bounded multi-rule long-URL check (<250ms), took ${elapsed.toFixed(1)}ms`);
});

test("isPersonaSurface, isSelectionButtonAllowed, and resolveSelectionGate fail closed on null options", () => {
  assert.equal(rules.isPersonaSurface(null), false);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/", null), true);
  assert.equal(rules.isSelectionButtonAllowed("not-a-url", null), false);
  assert.equal(rules.resolveSelectionGate(null), false);
});

test("seeded URL rule invariants: fail-closed parsing, port/host confinement, and hub exclusion", () => {
  function seeded(seed) {
    let s = seed >>> 0;
    return (max) => {
      s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
      return s % max;
    };
  }

  const schemes = ["", "*://", "http://", "https://", "ftp://"];
  const goodHosts = ["example.com", "sub.example.com", "münchen.de", "127.0.0.1", "127.0.0.01", "[::1]", "[0:0:0:0:0:0:0:1]", "*.example.com", "api.*", "[2001:db8::*]"];
  const badHosts = ["例子.测试\\admin", "例子.测试@evil.com", "user@example.com", "example.com\\x", "exa mple.com", "[::1", "[bad-v6]", ".example.com", "example..com"];
  const ports = ["", ":*", ":80", ":0080", ":443", ":0443", ":8080", ":08080", ":65536", ":abc", ":"];
  const paths = ["", "/", "/docs/*", "/docs/a?q=*", "?q=1", "/" + "*a".repeat(8) + "*b"];

  let compiledCount = 0;
  let rejectedCount = 0;
  let matchedCount = 0;
  let unmatchedCount = 0;

  for (let seed = 1; seed <= 120; seed++) {
    const next = seeded(seed);
    const scheme = schemes[next(schemes.length)];
    const useBadHost = next(4) === 0;
    const host = useBadHost ? badHosts[next(badHosts.length)] : goodHosts[next(goodHosts.length)];
    const port = ports[next(ports.length)];
    const path = paths[next(paths.length)];
    const rule = `${scheme}${host}${port}${path}`;

    const badPort = port === ":65536" || port === ":abc" || port === ":";
    const badScheme = scheme === "ftp://";
    const matcher = rules.compileRule(rule);

    if (useBadHost || badPort || badScheme) {
      assert.equal(matcher, null, `seed=${seed} malformed rule should compile to null: ${rule}`);
      rejectedCount++;
      continue;
    }

    assert.ok(matcher && typeof matcher.test === "function", `seed=${seed} valid rule should compile: ${rule}`);
    compiledCount++;

    // Hub origin must stay blocked even when rule matches it in whitelist mode.
    assert.equal(
      rules.isSelectionButtonAllowed("https://hub.example/page", {
        mode: "whitelist",
        rules: [rule, "*"],
        hubUrl: "https://hub.example",
      }),
      false,
      `seed=${seed} hub origin leaked in whitelist`,
    );

    // Path-separator smuggling can never match a host wildcard.
    assert.equal(
      rules.urlMatchesRule("https://evil.invalid/path/sub.example.com/docs/a", rule),
      false,
      `seed=${seed} host wildcard crossed slash for rule=${rule}`,
    );

    // IPv4 and IPv6 literal rules never bleed onto subdomains.
    if (host === "127.0.0.1" || host === "127.0.0.01") {
      assert.equal(matcher.test("https://evil.127.0.0.1/docs/a"), false, `seed=${seed} IPv4 subdomain bleed: ${rule}`);
    } else if (host === "[::1]" || host === "[0:0:0:0:0:0:0:1]") {
      assert.equal(matcher.test("https://evil.[::1]/docs/a"), false, `seed=${seed} IPv6 subdomain bleed: ${rule}`);
    }

    const explicitPort = port && port !== ":*" ? Number(port.slice(1)) : null;
    const probes = [
      "https://example.com/docs/a?q=1",
      "http://example.com:8080/docs/a",
      "https://sub.example.com/docs/a",
      "http://127.0.0.1/docs/a",
      "http://[::1]:8080/docs/a",
      "http://[2001:db8::1]/docs/a",
    ];
    for (const p of probes) {
      const hit = rules.urlMatchesRule(p, rule);
      if (hit) {
        const pu = new URL(p);
        if (scheme === "http://") assert.equal(pu.protocol, "http:", `seed=${seed} scheme mismatch: ${rule} vs ${p}`);
        if (scheme === "https://") assert.equal(pu.protocol, "https:", `seed=${seed} scheme mismatch: ${rule} vs ${p}`);
        if (explicitPort !== null) {
          const effPort = pu.port ? Number(pu.port) : pu.protocol === "https:" ? 443 : 80;
          assert.equal(effPort, explicitPort, `seed=${seed} port mismatch: ${rule} vs ${p}`);
        }
        matchedCount++;
      } else {
        unmatchedCount++;
      }
    }
  }

  assert.ok(
    compiledCount > 0 && rejectedCount > 0 && matchedCount > 0 && unmatchedCount > 0,
    `anti-vacuity: compiled=${compiledCount} rejected=${rejectedCount} matched=${matchedCount} unmatched=${unmatchedCount}`,
  );
});
