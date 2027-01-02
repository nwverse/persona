// Site and origin rules for the companion extension. Pure functions only: the active tab URL is untrusted
// input and every rule here mirrors the Hub's remote browser storage-state contract so a bad site fails
// closed before any permission request or read. The Hub re-validates every site, origin and cookie with
// the full Public Suffix List.

import { EXCEPTION_SUFFIXES, MULTI_LABEL_SUFFIXES, WILDCARD_SUFFIXES } from "./public-suffixes.js";

export const LOOPBACK_HOSTS = Object.freeze(["localhost", "127.0.0.1", "::1"]);

const STRICT_DNS_LABEL = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/;
const MATCH_PATTERN = /^(\*|https?):\/\/(\[[^\]]+\]|\*|\*\.[^/*]+|[^/*]+)(\/.*)$/;

export function isLoopbackHost(host) {
  return LOOPBACK_HOSTS.includes(String(host ?? "").toLowerCase());
}

export function isIPv4(host) {
  const parts = String(host ?? "").split(".");
  if (parts.length !== 4) return false;
  return parts.every((part) => /^(?:0|[1-9][0-9]{0,2})$/.test(part) && Number(part) <= 255);
}

export function isStrictDNSLabel(label) {
  return typeof label === "string" && label.length > 0 && label.length <= 63 && STRICT_DNS_LABEL.test(label);
}

// publicSuffixOf returns the public suffix of an already validated lowercase DNS host. Exception rules
// win over wildcard and exact rules; otherwise the longest matching rule applies, falling back to the
// last label (the PSL default rule).
export function publicSuffixOf(host) {
  const labels = host.split(".");
  let exception = "";
  for (const rule of EXCEPTION_SUFFIXES) {
    if (host === rule || host.endsWith("." + rule)) {
      if (rule.length > exception.length) exception = rule;
    }
  }
  if (exception) return exception.split(".").slice(1).join(".");
  for (let i = 0; i < labels.length; i++) {
    const suffix = labels.slice(i).join(".");
    if (MULTI_LABEL_SUFFIXES.has(suffix)) return suffix;
    if (labels.length - i >= 2) {
      const parent = labels.slice(i + 1).join(".");
      if (WILDCARD_SUFFIXES.has(parent)) return suffix;
    }
  }
  return labels[labels.length - 1];
}

// deriveSite derives the registrable site (eTLD+1) of a host, or the canonical loopback host for
// localhost, 127.0.0.1 and ::1. Non-loopback IP addresses, bare public suffixes, trailing dots and
// malformed labels are refused fail-closed.
export function deriveSite(rawHost) {
  const host = String(rawHost ?? "").toLowerCase();
  if (!host || host !== host.trim()) return { ok: false, error: "invalid_host" };
  if (host.endsWith(".")) return { ok: false, error: "invalid_host" };
  const bare = host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
  if (bare === "::1") return { ok: true, site: "::1", host: "::1", loopback: true };
  if (host.includes(":") || host.includes("[")) return { ok: false, error: "invalid_host" };
  if (isLoopbackHost(host)) return { ok: true, site: host, host, loopback: true };
  if (isIPv4(host)) return { ok: false, error: "ip_not_allowed" };
  if (host.length > 253 || host.includes("..")) return { ok: false, error: "invalid_host" };
  const labels = host.split(".");
  if (labels.length < 2) return { ok: false, error: "invalid_host" };
  if (!labels.every(isStrictDNSLabel)) return { ok: false, error: "invalid_host" };
  const suffix = publicSuffixOf(host);
  const suffixLabels = suffix.split(".").length;
  if (suffixLabels >= labels.length) return { ok: false, error: "public_suffix" };
  const site = labels.slice(labels.length - suffixLabels - 1).join(".");
  return { ok: true, site, host, loopback: false };
}

// siteFromUrl validates the active tab URL and returns its registrable site and exact origin. Only
// https URLs are accepted, except explicit loopback hosts where http is allowed as well. Default ports
// are omitted so the origin matches the Hub's canonical form.
export function siteFromUrl(rawUrl) {
  let url;
  try {
    url = new URL(String(rawUrl ?? ""));
  } catch {
    return { ok: false, error: "unsupported_scheme" };
  }
  const scheme = url.protocol.slice(0, -1).toLowerCase();
  if (scheme !== "https" && scheme !== "http") return { ok: false, error: "unsupported_scheme" };
  if (url.username || url.password) return { ok: false, error: "invalid_host" };
  const derived = deriveSite(url.hostname);
  if (!derived.ok) return derived;
  if (scheme === "http" && !derived.loopback) return { ok: false, error: "https_required" };
  const originHost = derived.site === "::1" ? "[::1]" : url.hostname.toLowerCase();
  const port = url.port ? `:${url.port}` : "";
  return {
    ok: true,
    scheme,
    site: derived.site,
    host: derived.host,
    loopback: derived.loopback,
    origin: `${scheme}://${originHost}${port}`,
  };
}

// siteOfDomain maps a cookie domain (with or without a leading dot) to the site it belongs to, or ""
// when the domain is not a valid registrable site.
export function siteOfDomain(domain) {
  let host = String(domain ?? "").toLowerCase();
  if (host.startsWith(".")) host = host.slice(1);
  if (host === "[::1]") host = "::1";
  if (isLoopbackHost(host)) return host;
  const derived = deriveSite(host);
  return derived.ok ? derived.site : "";
}

// permissionOriginsForSite returns the narrowest match patterns that cover the eTLD+1 and its
// subdomains. Non-loopback sites request both schemes so cookies on http and https are readable; only
// https origins are ever sent as storage-state origins. Loopback sites request only their own host.
export function permissionOriginsForSite(site) {
  const derived = deriveSite(site);
  if (!derived.ok || derived.site !== site) return [];
  if (site === "::1") return ["https://[::1]/*", "http://[::1]/*"];
  if (derived.loopback) return [`https://${site}/*`, `http://${site}/*`];
  return [`https://${site}/*`, `https://*.${site}/*`, `http://${site}/*`, `http://*.${site}/*`];
}

export function parseMatchPattern(pattern) {
  if (typeof pattern !== "string") return null;
  const match = MATCH_PATTERN.exec(pattern);
  if (!match) return null;
  const scheme = match[1];
  const host = match[2].toLowerCase();
  const path = match[3];
  if (!host.startsWith("[") && host.includes(":")) return null;
  return { scheme, host, path };
}

// patternCovers reports whether one match pattern fully covers another. Host patterns without a
// wildcard match only that exact host; "*.example.com" covers example.com and every subdomain; "*"
// covers every host. Paths only cover when the granted path is "/*" or identical.
export function patternCovers(grantedPattern, requiredPattern) {
  const granted = parseMatchPattern(grantedPattern);
  const required = parseMatchPattern(requiredPattern);
  if (!granted || !required) return false;
  if (required.scheme === "*") {
    if (granted.scheme !== "*") return false;
  } else if (granted.scheme !== "*" && granted.scheme !== required.scheme) {
    return false;
  }
  if (granted.path !== "/*" && granted.path !== required.path) return false;
  if (required.host === "*") return granted.host === "*";
  if (granted.host === "*") return true;
  if (granted.host.startsWith("*.")) {
    const base = granted.host.slice(2);
    const requiredBase = required.host.startsWith("*.") ? required.host.slice(2) : required.host;
    return required.host === granted.host || requiredBase === base || requiredBase.endsWith("." + base);
  }
  return required.host === granted.host;
}

// permissionCovers reports whether every required origin pattern is covered by the granted origins.
export function permissionCovers(grantedOrigins, requiredOrigins) {
  if (!Array.isArray(grantedOrigins) || !Array.isArray(requiredOrigins) || requiredOrigins.length === 0) return false;
  return requiredOrigins.every((required) => grantedOrigins.some((granted) => patternCovers(granted, required)));
}
