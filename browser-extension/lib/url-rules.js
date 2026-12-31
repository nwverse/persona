// URL rules deciding whether the in-page "Ask Persona" selection button may appear.
//
// This file intentionally has no ESM `export` statements: it is loaded both as a classic
// content script (manifest content_scripts, before content.js) and imported for its
// globalThis side effect by node:test. background/popup read/write the raw strings and do
// not need the matcher. Keeping one implementation here avoids content.js drifting from
// the unit-tested rules in a no-build extension.
(function installPersonaUrlRules(root) {
  const MODE_BLACKLIST = "blacklist";
  const MODE_WHITELIST = "whitelist";

  function normalizeMode(mode) {
    return mode === MODE_WHITELIST ? MODE_WHITELIST : MODE_BLACKLIST;
  }

  // Splits the textarea value (one rule per line) or a string array into trimmed,
  // non-empty rules. An array is used as given; a string is split on line breaks.
  function parseRules(raw) {
    if (Array.isArray(raw)) {
      return raw.map((r) => String(r ?? "").trim()).filter(Boolean);
    }
    return String(raw ?? "")
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
  }

  const FORBIDDEN_HOST_RE = /[\x00-\x20\x7f#/:<>?@[\\\]^|%]/;
  const IPV4_LITERAL_RE =
    /^(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/;
  const IPV6_WILDCARD_INNER_RE = /^[0-9a-f:.*]+$/i;
  const SUBDOMAIN_PREFIX_RE = /^[a-z0-9-]+(?:\.[a-z0-9-]+)*$/;

  function tryHttpUrl(raw) {
    try {
      const u = new URL(raw);
      return u.protocol === "http:" || u.protocol === "https:" ? u : null;
    } catch {
      return null;
    }
  }

  const compiledMatchers = new WeakMap();

  function targetFromUrl(u) {
    const scheme = u.protocol === "https:" ? "https" : "http";
    return {
      scheme,
      host: u.hostname.toLowerCase(),
      port: u.port ? Number(u.port) : scheme === "https" ? 443 : 80,
      url: u,
      rawPathAndQuery: null,
      pathAndQueryLower: null,
    };
  }

  // Parses a ":digits" port token into a canonical WHATWG 16-bit port (0..65535),
  // collapsing leading zeros (e.g. ":0443" -> 443). Returns null if malformed or out of range.
  function parsePort(portText) {
    if (!/^:\d+$/.test(portText)) return null;
    const trimmed = portText.slice(1).replace(/^0+(?=\d)/, "");
    if (trimmed.length > 5) return null;
    const num = Number(trimmed);
    return num >= 0 && num <= 65535 ? num : null;
  }

  // Splits authority into { host, port } where port is null (unspecified or ":*")
  // or a canonical 0..65535 integer. Returns null when syntax or port is invalid.
  function splitHostPort(hostPort) {
    if (!hostPort) return null;
    let host;
    let portText = "";
    if (hostPort.startsWith("[")) {
      const close = hostPort.indexOf("]");
      if (close <= 1) return null;
      host = hostPort.slice(0, close + 1);
      if (host.indexOf("[", 1) >= 0) return null;
      portText = hostPort.slice(close + 1);
      if (portText && !portText.startsWith(":")) return null;
    } else {
      if (hostPort.includes("[") || hostPort.includes("]")) return null;
      const colon = hostPort.indexOf(":");
      if (colon >= 0) {
        host = hostPort.slice(0, colon);
        portText = hostPort.slice(colon);
      } else {
        host = hostPort;
      }
    }
    if (!host) return null;
    if (!portText || portText === ":*") {
      return { host, port: null };
    }
    const port = parsePort(portText);
    if (port === null) return null;
    return { host, port };
  }

  function canonicalizeSingleHost(rawHost) {
    try {
      const u = new URL(`http://${rawHost}`);
      if (
        !u.hostname ||
        u.pathname !== "/" ||
        u.search !== "" ||
        u.hash !== "" ||
        u.port !== "" ||
        u.username !== "" ||
        u.password !== ""
      ) {
        return null;
      }
      return u.hostname;
    } catch {
      return null;
    }
  }

  // Validates and normalizes a rule host to canonical lowercase ASCII/punycode.
  // Returns { host, isBracketedIpv6, isIpv4, hasWildcard } or null if malformed.
  function normalizeHost(host) {
    if (!host) return null;
    const isBracketedIpv6 = host.startsWith("[") && host.endsWith("]");
    const hasWildcard = host.includes("*");

    if (isBracketedIpv6) {
      const inner = host.slice(1, -1);
      if (!inner || /[\[\]\s\x00-\x1f\x7f]/.test(inner)) return null;
      if (!hasWildcard) {
        const canonical = canonicalizeSingleHost(host);
        if (!canonical || !canonical.startsWith("[") || !canonical.endsWith("]")) return null;
        return { host: canonical.toLowerCase(), isBracketedIpv6: true, isIpv4: false, hasWildcard: false };
      }
      if (!IPV6_WILDCARD_INNER_RE.test(inner)) return null;
      return { host: host.toLowerCase(), isBracketedIpv6: true, isIpv4: false, hasWildcard: true };
    }

    if (FORBIDDEN_HOST_RE.test(host)) return null;
    const dotted = host.replace(/[\u3002\uff0e\uff61]/g, ".");
    if (FORBIDDEN_HOST_RE.test(dotted)) return null;
    if (dotted.startsWith(".") || dotted.includes("..")) return null;

    if (!hasWildcard) {
      const canonical = canonicalizeSingleHost(dotted);
      if (!canonical || canonical.startsWith("[") || canonical.startsWith(".") || canonical.includes("..")) {
        return null;
      }
      const lower = canonical.toLowerCase();
      return {
        host: lower,
        isBracketedIpv6: false,
        isIpv4: IPV4_LITERAL_RE.test(lower),
        hasWildcard: false,
      };
    }

    const labels = dotted.split(".");
    const normalizedLabels = [];
    for (let i = 0; i < labels.length; i++) {
      const label = labels[i];
      if (!label) {
        if (i === labels.length - 1) {
          normalizedLabels.push("");
          continue;
        }
        return null;
      }
      if (label.includes("*")) {
        if (/[^\x00-\x7f]/.test(label)) return null;
        normalizedLabels.push(label.toLowerCase());
        continue;
      }
      if (/[^\x00-\x7f]/.test(label)) {
        const canonicalLabel = canonicalizeSingleHost(label);
        if (!canonicalLabel || canonicalLabel.includes(".") || canonicalLabel.startsWith("[")) {
          return null;
        }
        normalizedLabels.push(canonicalLabel.toLowerCase());
      } else {
        normalizedLabels.push(label.toLowerCase());
      }
    }
    return {
      host: normalizedLabels.join("."),
      isBracketedIpv6: false,
      isIpv4: false,
      hasWildcard: true,
    };
  }

  function encodeUrlChars(text, extraChars) {
    let out = "";
    for (const ch of text) {
      const cp = ch.codePointAt(0);
      if (cp <= 0x1f || cp >= 0x7f || extraChars.includes(ch)) {
        if (ch === "'") {
          out += "%27";
        } else {
          try {
            out += encodeURIComponent(ch);
          } catch {
            out += "%EF%BF%BD";
          }
        }
      } else {
        out += ch;
      }
    }
    return out;
  }

  function normalizePathPart(pathPart) {
    const queryAt = pathPart.indexOf("?");
    const rawPath = queryAt >= 0 ? pathPart.slice(0, queryAt) : pathPart;
    const rawQuery = queryAt >= 0 ? pathPart.slice(queryAt) : "";
    return encodeUrlChars(rawPath, ' "<>`{}') + (rawQuery ? encodeUrlChars(rawQuery, ' "<>\'') : "");
  }

  // Linear-time "*"-only glob compiler and matcher (zero RegExp backtracking).
  function compileGlob(pattern) {
    const collapsed = pattern.replace(/\*+/g, "*");
    if (!collapsed.includes("*")) {
      return { exact: collapsed, first: "", last: "", middle: null };
    }
    const parts = collapsed.split("*");
    return {
      exact: null,
      first: parts[0],
      last: parts[parts.length - 1],
      middle: parts.slice(1, -1),
    };
  }

  function matchGlob(glob, text) {
    if (glob.exact !== null) return text === glob.exact;
    if (glob.first && !text.startsWith(glob.first)) return false;
    if (glob.last && !text.endsWith(glob.last)) return false;
    let pos = glob.first.length;
    const end = text.length - glob.last.length;
    if (pos > end) return false;
    for (let i = 0; i < glob.middle.length; i++) {
      const seg = glob.middle[i];
      const idx = text.indexOf(seg, pos);
      if (idx === -1 || idx + seg.length > end) return false;
      pos = idx + seg.length;
    }
    return true;
  }

  function parseTargetUrl(raw) {
    const s = typeof raw === "string" ? raw : String(raw ?? "");
    if (/[\x00-\x1f\x7f]/.test(s)) return null;
    const prefix = s.slice(0, 8).toLowerCase();
    let scheme;
    let rest;
    if (prefix === "https://") {
      scheme = "https";
      rest = s.slice(8);
    } else if (prefix.startsWith("http://")) {
      scheme = "http";
      rest = s.slice(7);
    } else {
      return null;
    }

    const slash = rest.indexOf("/");
    const query = rest.indexOf("?");
    const sep = slash >= 0 && (query < 0 || slash < query) ? slash : query;
    const authority = sep === -1 ? rest : rest.slice(0, sep);
    const pathAndQuery = sep === -1 ? "" : rest.slice(sep);
    if (!authority || /[\s\x00-\x1f\x7f@\\#]/.test(authority)) return null;

    let host;
    let portText = "";
    if (authority.startsWith("[")) {
      const close = authority.indexOf("]");
      if (close <= 1) return null;
      host = authority.slice(0, close + 1);
      const inner = host.slice(1, -1);
      if (!/^[0-9a-f:.]+$/i.test(inner)) return null;
      portText = authority.slice(close + 1);
    } else {
      if (authority.includes("[") || authority.includes("]")) return null;
      const colon = authority.indexOf(":");
      if (colon >= 0) {
        host = authority.slice(0, colon);
        portText = authority.slice(colon);
      } else {
        host = authority;
      }
    }
    if (!host) return null;

    let port;
    if (!portText) {
      port = scheme === "https" ? 443 : 80;
    } else {
      port = parsePort(portText);
      if (port === null) return null;
    }

    return {
      scheme,
      host: host.toLowerCase(),
      port,
      rawPathAndQuery: pathAndQuery,
      pathAndQueryLower: null,
    };
  }

  // Compiles one rule into a linear-time matcher ({ test(url) }) tested against the normalized URL
  // (always http/https, trailing "/" present, credentials and hash removed). Returns null when empty
  // or malformed.
  //
  // Accepted forms ("*" is the only wildcard):
  //   example.com                 host itself + every subdomain, any port/path
  //   *.example.com               any matching host (here: subdomains), any path
  //   example.com/news/*          host exactly example.com, path glob
  //   *shop*.example.com/p?x=*    wildcards in host, path and query
  //   https://example.com/x       explicit scheme (http:// or https://)
  function compileRule(ruleRaw) {
    let rule = String(ruleRaw ?? "").trim();
    const hashAt = rule.indexOf("#");
    if (hashAt >= 0) rule = rule.slice(0, hashAt).trim();
    if (!rule) return null;

    let schemeMode = "any";
    const schemeMatch = /^([a-z][a-z0-9+.-]*|\*):\/\//i.exec(rule);
    if (schemeMatch) {
      const scheme = schemeMatch[1].toLowerCase();
      if (scheme === "*") schemeMode = "any";
      else if (scheme === "http" || scheme === "https") schemeMode = scheme;
      else return null; // unsupported scheme rule (chrome://, about:, ...): ignore it
      rule = rule.slice(schemeMatch[0].length);
    }

    const slash = rule.indexOf("/");
    const query = rule.indexOf("?");
    const sep = slash >= 0 && (query < 0 || slash < query) ? slash : query;
    const hostPort = sep === -1 ? rule : rule.slice(0, sep);
    let pathPart = sep === -1 ? "" : rule.slice(sep);
    if (pathPart.startsWith("?")) pathPart = `/${pathPart}`;
    if (!hostPort) return null;

    const split = splitHostPort(hostPort);
    if (!split) return null;
    const hostInfo = normalizeHost(split.host);
    if (!hostInfo) return null;

    const rulePort = split.port;
    const allowSubdomains = sep === -1 && !hostInfo.hasWildcard && !hostInfo.isBracketedIpv6 && !hostInfo.isIpv4;
    const hostGlob = hostInfo.hasWildcard
      ? compileGlob(hostInfo.isBracketedIpv6 ? hostInfo.host.slice(1, -1) : hostInfo.host)
      : null;
    const pathGlob = sep === -1 ? null : compileGlob(normalizePathPart(pathPart).toLowerCase());
    const dotRuleHost = `.${hostInfo.host}`;

    function testTarget(target) {
      if (schemeMode !== "any" && target.scheme !== schemeMode) return false;
      if (rulePort !== null && target.port !== rulePort) return false;

      if (hostGlob) {
        if (hostInfo.isBracketedIpv6) {
          if (!target.host.startsWith("[") || !target.host.endsWith("]")) return false;
          if (!matchGlob(hostGlob, target.host.slice(1, -1))) return false;
        } else if (!matchGlob(hostGlob, target.host)) {
          return false;
        }
      } else if (allowSubdomains) {
        if (target.host !== hostInfo.host) {
          if (!target.host.endsWith(dotRuleHost)) return false;
          const prefix = target.host.slice(0, target.host.length - dotRuleHost.length);
          if (!SUBDOMAIN_PREFIX_RE.test(prefix)) return false;
        }
      } else if (target.host !== hostInfo.host) {
        return false;
      }

      if (pathGlob) {
        if (target.pathAndQueryLower === null) {
          const rawPQ =
            target.rawPathAndQuery !== null
              ? target.rawPathAndQuery
              : `${target.url.pathname}${target.url.search}`;
          target.pathAndQueryLower = rawPQ.toLowerCase();
        }
        return matchGlob(pathGlob, target.pathAndQueryLower);
      }
      return true;
    }

    const matcher = {
      test(rawTarget) {
        const target = parseTargetUrl(rawTarget);
        return target ? testTarget(target) : false;
      },
    };
    compiledMatchers.set(matcher, testTarget);
    return matcher;
  }

  function urlMatchesRule(rawUrl, rule) {
    const u = tryHttpUrl(rawUrl);
    const matcher = compileRule(rule);
    if (!u || !matcher) return false;
    return compiledMatchers.get(matcher)(targetFromUrl(u));
  }

  function urlObjectMatchesAnyRule(u, rules) {
    const target = targetFromUrl(u);
    return parseRules(rules).some((rule) => {
      const matcher = compileRule(rule);
      return matcher ? compiledMatchers.get(matcher)(target) : false;
    });
  }

  function urlMatchesAnyRule(rawUrl, rules) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;
    return urlObjectMatchesAnyRule(u, rules);
  }

  function originOf(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.origin : "";
  }

  /**
   * The blacklist line used by "Disable on this site": the bare host. A bare
   * host rule already matches the host itself and every subdomain, any port and
   * path, so no "*." / "/*" decoration is needed. Returns "" for non-http(s).
   */
  function hostRuleForUrl(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.hostname : "";
  }

  /**
   * Appends one rule to newline-separated rule text without duplicates, keeping
   * existing comments/order. Returns the new text. Empty input starts a list.
   */
  function appendRule(rulesText, rule) {
    const line = String(rule ?? "").trim();
    if (!line) return String(rulesText ?? "");
    const existing = parseRules(rulesText);
    if (existing.some((r) => r.toLowerCase() === line.toLowerCase())) {
      return String(rulesText ?? "").replace(/\s*$/, "");
    }
    const base = String(rulesText ?? "").replace(/\s+$/, "");
    return base ? `${base}\n${line}` : line;
  }

  /** Removes every line equal to `rule` (case-insensitive); preserves other lines. */
  function removeRule(rulesText, rule) {
    const line = String(rule ?? "").trim().toLowerCase();
    if (!line) return String(rulesText ?? "");
    return String(rulesText ?? "")
      .split(/\r?\n/)
      .filter((l) => l.trim().toLowerCase() !== line)
      .join("\n")
      .replace(/^\s+|\s+$/g, "");
  }

  /**
   * Detects a first-party Persona Web surface independently of which host the
   * hub is reached through. The stored hubUrl origin alone misses the same hub
   * opened over a different IP / LAN address / domain (127.0.0.1 vs
   * 10.x vs persona.example), which produced a duplicate Ask Persona pill next
   * to Persona Web's own selection toolbar.
   *
   * Signals collected by the content script from the live document:
   *  - hubOriginMatch: location origin equals the connected hubUrl/blockedOrigins
   *  - personaMeta:    apple-mobile-web-app-title/content == "Persona" (static index.html)
   *  - appShell:       rendered [data-app-shell] (signed-in application shell)
   */
  function isPersonaSurface(signals = {}) {
    if (!signals || typeof signals !== "object") return false;
    if (signals.hubOriginMatch) return true;
    if (signals.personaMeta === true) return true;
    if (signals.appShell === true) return true;
    return false;
  }

  /**
   * Single decision for showing the selection button.
   *
   * opts.mode: "blacklist" (default; a matching rule hides the button) or
   *            "whitelist" (the button appears only on a matching rule).
   * opts.rules: string[] or newline-separated text.
   * opts.hubUrl / opts.blockedOrigins: connected Persona hub origins that are ALWAYS
   *            excluded, in either mode, because Persona Web already offers its own
   *            in-page selection comments and the two bubbles would overlap.
   * opts.personaMeta / opts.appShell: first-party page markers (see isPersonaSurface).
   */
  function isSelectionButtonAllowed(rawUrl, opts = {}) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;

    const o = opts && typeof opts === "object" ? opts : {};
    const blocked = Array.isArray(o.blockedOrigins) ? o.blockedOrigins.slice() : [];
    if (o.hubUrl) blocked.push(o.hubUrl);
    let hubOriginMatch = false;
    for (const candidate of blocked) {
      const origin = originOf(candidate);
      if (origin && origin === u.origin) {
        hubOriginMatch = true;
        break;
      }
    }
    if (isPersonaSurface({ hubOriginMatch, personaMeta: o.personaMeta, appShell: o.appShell })) {
      return false;
    }

    const matched = urlObjectMatchesAnyRule(u, o.rules);
    return normalizeMode(o.mode) === MODE_WHITELIST ? matched : !matched;
  }

  /**
   * Fail-closed gate used by the content script. Before the first settings read
   * resolves (`ready === false`) the button must stay hidden, otherwise a fast
   * selection could flash the button under the implicit empty-blacklist default.
   * A detected first-party Persona surface stays hidden even once ready.
   */
  function resolveSelectionGate(gate) {
    if (!gate || typeof gate !== "object") return false;
    const { ready = false, url, mode, rules, hubUrl, blockedOrigins, personaMeta, appShell } = gate;
    if (!ready) return false;
    return isSelectionButtonAllowed(url, { mode, rules, hubUrl, blockedOrigins, personaMeta, appShell });
  }

  root.PersonaUrlRules = {
    MODE_BLACKLIST,
    MODE_WHITELIST,
    normalizeMode,
    parseRules,
    compileRule,
    urlMatchesRule,
    urlMatchesAnyRule,
    originOf,
    hostRuleForUrl,
    appendRule,
    removeRule,
    isPersonaSurface,
    isSelectionButtonAllowed,
    resolveSelectionGate,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
