package nodebrowser

import (
	"encoding/json"
	"strings"
)

// cdpBlockedPrefixes are entire CDP domains unconditionally forbidden from browser_run scripts on Linux CDP:
// global browser control, target escape, credential/storage/filesystem/extension/stream/device access, and
// TLS/security weakening.
var cdpBlockedPrefixes = []string{
	"browser.",
	"target.",
	"storage.",
	"domstorage.",
	"indexeddb.",
	"cachestorage.",
	"security.",
	"io.",
	"extensions.",
	"filesystem.",
	"webauthn.",
	"fedcm.",
	"deviceaccess.",
}

// cdpBlockedMethods are individual CDP commands unconditionally forbidden from browser_run scripts on Linux CDP:
// cookie/credential exfiltration, out-of-band resource fetches bypassing Fetch/site policy, download path escape,
// local file upload, and network interception/cache wipe.
var cdpBlockedMethods = map[string]bool{
	"network.getallcookies":              true,
	"network.getcookies":                 true,
	"network.clearbrowsercookies":        true,
	"network.clearbrowsercache":          true,
	"network.setcookies":                 true,
	"network.setcookie":                  true,
	"network.deletecookies":              true,
	"network.setrequestinterception":     true,
	"network.loadnetworkresource":        true,
	"page.setdownloadbehavior":           true,
	"page.setinterceptfilechooserdialog": true,
	"page.handlefilechooser":             true,
	"dom.setfileinputfiles":              true,
}

// isCDPMethodBlocked reports whether method is forbidden from a browser_run script's page.cdp(...) call.
func isCDPMethodBlocked(method string, allowlist bool) (bool, string) {
	norm := strings.ToLower(strings.TrimSpace(method))
	if norm == "" {
		return true, "page.cdp: method is required"
	}
	for _, prefix := range cdpBlockedPrefixes {
		if strings.HasPrefix(norm, prefix) {
			return true, "page.cdp: " + prefix + "* methods are blocked for credential and browser isolation"
		}
	}
	if cdpBlockedMethods[norm] {
		return true, "page.cdp: method " + strings.TrimSpace(method) + " is blocked for credential and browser isolation"
	}
	if allowlist {
		if strings.HasPrefix(norm, "fetch.") {
			return true, "browser_site_guard_required: Fetch.* is reserved while permissions.browser.sites is declared"
		}
		if norm == "page.disable" {
			return true, "browser_site_guard_required: Page.disable is reserved while permissions.browser.sites is declared"
		}
		if norm == "page.navigatetohistoryentry" {
			return true, "browser_site_guard_required: historical navigation is not available while permissions.browser.sites is declared"
		}
	}
	return false, ""
}

// cdpSnapshotExpr returns a self-contained JS expression that generates an accessible [ref=N] snapshot of the target
// document, records element references on globalThis.__personaRefs, and records the structured semantic payload on
// globalThis.__personaSemanticRaw for cdpCollectSemanticTree. It never reads password input values.
func cdpSnapshotExpr(full bool) string {
	fullLit := "false"
	if full {
		fullLit = "true"
	}
	return `(function(full) {
  const refs = Object.create(null);
  const semantic = [];
  globalThis.__personaSemanticRefs = Object.create(null);
  let nextRef = 1;
  let sawSecure = false;
  const lines = [];
  const vw = window.innerWidth || 1280;
  const vh = window.innerHeight || 800;
  const title = document.title || "";
  if (title) lines.push("title: " + title);
  const clip = (s, n) => {
    s = String(s || "").replace(/\s+/g, " ").trim();
    return s.length > n ? s.slice(0, n) + "…" : s;
  };
  const visible = (el) => {
    if (!el || el.nodeType !== 1) return false;
    if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === "none" || style.visibility === "hidden" || style.opacity === "0") return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0 && rect.height <= 0) return false;
    if (!full && (rect.bottom < 0 || rect.top > vh || rect.right < 0 || rect.left > vw)) return false;
    return true;
  };
  const clipRole = (s) => {
    s = String(s || "").replace(/\s+/g, " ").trim().toLowerCase();
    // Bound the role attribute before it is copied into the raw payload; Go re-bounds rune-safely before hashing and
    // emitting the role, so a multi-kilobyte value can never inflate a tree or fingerprint.
    return s.length > 64 ? s.slice(0, 64) : s;
  };
  const roleOf = (el) => {
    const r = el.getAttribute("role");
    if (r) return clipRole(r);
    const tag = el.tagName.toLowerCase();
    if (tag === "a" && el.hasAttribute("href")) return "link";
    if (tag === "button") return "button";
    if (tag === "textarea") return "textbox";
    if (tag === "select") return "combobox";
    if (tag === "input") {
      const t = (el.getAttribute("type") || "text").toLowerCase();
      if (t === "button" || t === "submit" || t === "reset") return "button";
      if (t === "checkbox") return "checkbox";
      if (t === "radio") return "radio";
      if (t === "password") return "password";
      return "textbox";
    }
    if (/^h[1-6]$/.test(tag)) return "heading";
    return "";
  };
  const labelOf = (el, secure) => {
    const aria = el.getAttribute("aria-label");
    if (aria) return clip(aria, 120);
    if (!secure) {
      const labelledBy = el.getAttribute("aria-labelledby");
      if (labelledBy) {
        try {
          const ids = String(labelledBy).split(/\s+/).filter(Boolean);
          const parts = [];
          for (const id of ids) {
            const refEl = document.getElementById ? document.getElementById(id) : null;
            if (refEl && !hasSecureSubtree(refEl)) parts.push(refEl.innerText || refEl.textContent || "");
          }
          const joined = clip(parts.join(" "), 120);
          if (joined) return joined;
        } catch (_) {}
      }
      if (el.id) {
        try {
          const lbl = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
          if (lbl && !hasSecureSubtree(lbl)) return clip(lbl.innerText || lbl.textContent, 120);
        } catch (_) {}
      }
    }
    const ph = el.getAttribute("placeholder");
    if (ph) return clip(ph, 120);
    const alt = el.getAttribute("alt") || el.getAttribute("title");
    if (alt) return clip(alt, 120);
    if (secure) {
      const name = el.getAttribute("name");
      return name ? clip(name, 120) : "";
    }
    if (hasSecureSubtree(el)) return "";
    return clip(el.innerText || el.textContent, 120);
  };
  const secureOf = (el) => {
    if (!el || el.nodeType !== 1) return false;
    const roleTokens = String(el.getAttribute("role") || "").trim().toLowerCase().split(/\s+/);
    const tag = el.tagName.toLowerCase();
    const typeAttr = String(el.getAttribute("type") || "").toLowerCase();
    return roleTokens.indexOf("password") >= 0 || (tag === "input" && (typeAttr === "password" || el.type === "password"));
  };
  const hasSecureAncestorOrSelf = (node) => {
    const seen = new Set();
    let cur = node;
    while (cur && cur.nodeType === 1) {
      if (seen.has(cur)) return true;
      seen.add(cur);
      if (secureOf(cur)) return true;
      cur = cur.parentElement;
    }
    return false;
  };
  const hasSecureSubtree = (node) => {
    if (!node || node.nodeType !== 1) return false;
    if (hasSecureAncestorOrSelf(node)) return true;
    try {
      if (node.querySelectorAll) {
        const found = node.querySelectorAll('input[type="password"], [role]');
        if (found) {
          for (let j = 0; j < found.length; j++) {
            if (hasSecureAncestorOrSelf(found[j])) return true;
          }
        }
      }
    } catch (_) {}
    return false;
  };
  const hasSecureDomMatch = () => {
    const selectors = ['input[type="password"]', '[role]', '[role="password"]', '[role="password" i]'];
    for (const sel of selectors) {
      try {
        if (document.querySelector) {
          const found = document.querySelector(sel);
          if (found && secureOf(found)) return true;
        }
      } catch (_) {}
      try {
        if (document.querySelectorAll) {
          const foundList = document.querySelectorAll(sel);
          if (foundList) {
            for (let j = 0; j < foundList.length; j++) {
              if (secureOf(foundList[j])) return true;
            }
          }
        }
      } catch (_) {}
    }
    return false;
  };
  const identifierOf = (el) => {
    const raw = el.id || el.getAttribute("name") || el.getAttribute("data-testid") || el.getAttribute("data-test") || el.getAttribute("data-qa") || "";
    return clip(raw, 120);
  };
  const helpOf = (el) => clip(el.getAttribute("placeholder") || el.getAttribute("aria-description") || "", 120);
  const domPathOf = (el) => {
    const parts = [];
    let cur = el;
    for (let depth = 0; cur && cur.nodeType === 1 && cur !== document.documentElement && depth < 16; depth++) {
      const tag = cur.tagName.toLowerCase();
      let idx = 1;
      let sib = cur.previousElementSibling;
      while (sib) {
        if (sib.tagName === cur.tagName) idx++;
        sib = sib.previousElementSibling;
      }
      let part = tag + ":" + idx;
      if (cur.id) part += "#" + clip(cur.id, 40);
      parts.push(part);
      cur = cur.parentElement;
    }
    parts.reverse();
    return clip(parts.join("/"), 300);
  };
  const safeNum = (v, d) => {
    const n = Number(v);
    return Number.isFinite(n) ? n : d;
  };
  const clampCoord = (v) => {
    const n = safeNum(v, 0);
    return Math.max(-100000, Math.min(100000, Math.round(n)));
  };
  const interactiveSel = 'a[href],button,input,textarea,select,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="radio"],[role="combobox"],[role="tab"],[role="menuitem"],[role="password"],[contenteditable="true"],h1,h2,h3,h4';
  const nodes = document.querySelectorAll(interactiveSel);
  for (let i = 0; i < nodes.length && lines.length < 400 && semantic.length < 400; i++) {
    const el = nodes[i];
    if (!el || el.nodeType !== 1) continue;
    const preSecure = hasSecureAncestorOrSelf(el);
    if (preSecure) sawSecure = true;
    if (!visible(el)) continue;
    const role = roleOf(el);
    if (!role) continue;
    const tag = el.tagName.toLowerCase();
    const secure = preSecure || role === "password";
    const label = labelOf(el, secure);
    if (role === "heading") {
      if (label) lines.push("heading " + JSON.stringify(label));
      continue;
    }
    const ref = nextRef++;
    refs[ref] = el;
    let line = "[ref=" + ref + "] " + role;
    if (label) line += " " + JSON.stringify(label);
    if (tag === "a" && el.href) line += " (" + clip(el.href, 120) + ")";
    if (tag === "input") {
      const t = (el.getAttribute("type") || el.type || "text").toLowerCase();
      if (!secure && role !== "password" && t !== "password" && el.type !== "password") {
        if (t === "checkbox" || t === "radio") {
          line += el.checked ? " [checked]" : " [unchecked]";
        } else if (el.value) {
          line += " value=" + JSON.stringify(clip(el.value, 80));
        }
      }
    } else if (!secure && tag === "textarea" && el.value) {
      line += " value=" + JSON.stringify(clip(el.value, 80));
    } else if (!secure && tag === "select" && el.selectedIndex >= 0 && el.options[el.selectedIndex]) {
      line += " value=" + JSON.stringify(clip(el.options[el.selectedIndex].text, 80));
    }
    lines.push(line);
    const rect = el.getBoundingClientRect();
    semantic.push({
      n: ref,
      role: role,
      title: label,
      identifier: identifierOf(el),
      help: helpOf(el),
      enabled: !(el.disabled || el.getAttribute("aria-disabled") === "true"),
      focused: document.activeElement === el,
      secure: secure,
      x: clampCoord(rect.left),
      y: clampCoord(rect.top),
      width: clampCoord(rect.width),
      height: clampCoord(rect.height),
      path: domPathOf(el)
    });
  }
  if (!sawSecure && hasSecureDomMatch()) sawSecure = true;
  const bodyText = sawSecure ? "" : clip(document.body && (document.body.innerText || document.body.textContent) || "", 4000);
  if (bodyText && lines.length < 5) lines.push("text: " + bodyText);
  const scale = safeNum(window.devicePixelRatio, 1);
  globalThis.__personaSemanticRaw = {
    url: String(location.href || ""),
    title: title,
    window: {
      x: safeNum(window.screenX, 0),
      y: safeNum(window.screenY, 0),
      width: safeNum(window.innerWidth, vw),
      height: safeNum(window.innerHeight, vh),
      scale: scale > 0 ? scale : 1
    },
    elements: semantic
  };
  globalThis.__personaRefs = refs;
  return lines.join("\n");
})(` + fullLit + `)`
}

// cdpNeedsLoginExpr performs strictly read-only structural login/2FA/CAPTCHA/SSO detection.
// It NEVER reads input values, document.cookie, or web storage.
const cdpNeedsLoginExpr = `(function() {
  const visible = (el) => {
    if (!el || el.nodeType !== 1) return false;
    if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;
    const s = window.getComputedStyle(el);
    if (!s || s.display === "none" || s.visibility === "hidden" || s.opacity === "0") return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  };
  const captchaSel = 'iframe[src*="recaptcha"],iframe[src*="hcaptcha"],iframe[src*="turnstile"],iframe[src*="arkoselabs"],iframe[src*="geetest"],.g-recaptcha,.h-captcha,.cf-turnstile,[data-sitekey]';
  for (const el of document.querySelectorAll(captchaSel)) {
    if (visible(el)) return { needs_login: true, reason: "captcha" };
  }
  for (const el of document.querySelectorAll('input[type="password"]')) {
    if (visible(el)) return { needs_login: true, reason: "password_form" };
  }
  const otpRe = /\b(otp|totp|2fa|mfa|passcode|verification[\s_-]*code|auth[\s_-]*code|one[\s_-]*time)\b|验证码|動態碼|二段階/i;
  for (const el of document.querySelectorAll('input')) {
    if (!visible(el)) continue;
    const ac = (el.getAttribute("autocomplete") || "").toLowerCase();
    const meta = [el.getAttribute("name"), el.id, el.getAttribute("placeholder"), el.getAttribute("aria-label")].filter(Boolean).join(" ");
    if (ac === "one-time-code" || otpRe.test(meta)) {
      return { needs_login: true, reason: "mfa_or_otp" };
    }
  }
  const href = String(location.href || "").toLowerCase();
  const loginUrlRe = /(\/login|\/signin|\/sign-in|\/auth\/|\/oauth|\/sso|accounts\.google\.com|login\.microsoftonline\.com|github\.com\/login)/i;
  if (loginUrlRe.test(href)) {
    const hasForm = !!document.querySelector('form input, button[type="submit"]');
    if (hasForm) return { needs_login: true, reason: "sign_in_required" };
  }
  return { needs_login: false, reason: "" };
})()`

const cdpResolveElementHelperJS = `
  const __resolveTarget = (target) => {
    const raw = String(target || "").trim();
    if (!raw) return { error: "empty target" };
    const refMatch = raw.match(/^(?:@|ref=)(\d+|e_[A-Za-z0-9_]+)$/);
    if (refMatch) {
      const token = refMatch[1];
      if (/^\d+$/.test(token)) {
        const n = Number(token);
        const refs = globalThis.__personaRefs || {};
        const el = refs[n];
        if (!el || !el.isConnected) return { error: "Stale ref @" + n };
        return { el: el };
      }
      const refs = globalThis.__personaRefs || {};
      const semantic = globalThis.__personaSemanticRefs || {};
      let el = semantic[token];
      if (el === undefined || el === null) el = refs[token];
      if (typeof el === "number" || (typeof el === "string" && /^\d+$/.test(el))) el = refs[Number(el)];
      if (!el || !el.isConnected) return { error: "Stale ref @" + token };
      return { el: el };
    }
    if (raw.startsWith("text=")) {
      const needle = raw.slice(5).trim().toLowerCase();
      const cands = document.querySelectorAll('a,button,input,textarea,select,[role="button"],[role="link"],label,span,div');
      for (const el of cands) {
        const s = window.getComputedStyle(el);
        if (!s || s.display === "none" || s.visibility === "hidden") continue;
        const txt = String(el.innerText || el.textContent || el.getAttribute("aria-label") || el.getAttribute("placeholder") || "").replace(/\s+/g, " ").trim().toLowerCase();
        if (txt === needle || (needle && txt.includes(needle))) return { el: el };
      }
      return { error: "target not found: " + raw };
    }
    try {
      const el = document.querySelector(raw);
      if (!el) return { error: "selector not found: " + raw };
      return { el: el };
    } catch (e) {
      return { error: "invalid selector " + raw + ": " + String(e && e.message || e) };
    }
  };
`

func cdpClickExpr(target string) string {
	tJSON, _ := json.Marshal(target)
	return `(function(target) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  if (res.error) return res;
  const el = res.el;
  try { el.scrollIntoView({ block: "center", inline: "center" }); } catch (_) {}
  const r = el.getBoundingClientRect();
  if (r.width > 0 && r.height > 0) {
    return { ok: true, x: r.left + r.width / 2, y: r.top + r.height / 2 };
  }
  el.click();
  return { ok: true, clicked: true };
})(` + string(tJSON) + `)`
}

func cdpFillExpr(target, value string) string {
	tJSON, _ := json.Marshal(target)
	vJSON, _ := json.Marshal(value)
	return `(function(target, value) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  if (res.error) return res;
  const el = res.el;
  try { el.scrollIntoView({ block: "center", inline: "center" }); } catch (_) {}
  try { el.focus(); } catch (_) {}
  const tag = (el.tagName || "").toLowerCase();
  if (tag === "input" || tag === "textarea") {
    const proto = tag === "textarea" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const desc = Object.getOwnPropertyDescriptor(proto, "value");
    if (desc && typeof desc.set === "function") {
      desc.set.call(el, value);
    } else {
      el.value = value;
    }
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    return { ok: true };
  }
  if (el.isContentEditable) {
    el.textContent = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
    return { ok: true };
  }
  return { error: "target is not an editable field" };
})(` + string(tJSON) + `, ` + string(vJSON) + `)`
}

func cdpHasSelectorExpr(target string) string {
	tJSON, _ := json.Marshal(target)
	return `(function(target) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  return !res.error;
})(` + string(tJSON) + `)`
}

// cdpRunnerWrapperExpr wraps the user's async browser_run script inside an isolated about:blank runner target.
// Every page.* / task.* action delegates through __personaCdpHost to Go host CDP handlers operating on the session's
// tab(s), so cross-origin navigations on p1 never tear down the runner script.
func cdpRunnerWrapperExpr(userScript string) string {
	return cdpRunnerWrapperExprMode(userScript, false)
}

func cdpRunnerWrapperExprMode(userScript string, readOnly bool) string {
	scriptJSON, _ := json.Marshal("\"use strict\";\n" + userScript)
	pageMethods := `goto: (url, opts) => __callHost("goto", alias, [url, opts || {}]),
    reload: (opts) => __callHost("reload", alias, [opts || {}]),
    snapshot: (opts) => __callHost("snapshot", alias, [opts || {}]),
    click: (target, opts) => __callHost("click", alias, [target, opts || {}]),
    fill: (target, value, opts) => __callHost("fill", alias, [target, value, opts || {}]),
    press: (key) => __callHost("press", alias, [key]),
    waitForURL: (pattern, opts) => __callHost("waitForURL", alias, [pattern instanceof RegExp ? { regex: pattern.source, flags: pattern.flags } : pattern, opts || {}]),
    waitForSelector: (target, opts) => __callHost("waitForSelector", alias, [target, opts || {}]),
    title: () => __callHost("title", alias, []),
    url: () => __callHost("url", alias, []),
    evaluate: (fn, arg) => __callHost("evaluate", alias, [typeof fn === "function" ? fn.toString() : String(fn), arg === undefined ? null : arg, typeof fn === "function"]),
    keyboard: {
      type: (text) => __callHost("keyboard.type", alias, [text]),
      press: (key) => __callHost("press", alias, [key]),
    },
    mouse: {
      click: (x, y) => __callHost("mouse.click", alias, [x, y]),
    },
    cdp: (method, params) => __callHost("cdp", alias, [method, params || {}]),`
	taskMethods := `page: (name) => __getPage(name),
    newPage: async () => {
      const alias = await __callHost("newPage", "p1", []);
      return __getPage(alias);
    },
    finish: (opts) => __callHost("finish", "p1", [opts || {}]),`
	if readOnly {
		pageMethods = `snapshot: (opts) => __callHost("snapshot", alias, [opts || {}]),
    waitForURL: (pattern, opts) => __callHost("waitForURL", alias, [pattern instanceof RegExp ? { regex: pattern.source, flags: pattern.flags } : pattern, opts || {}]),
    waitForSelector: (target, opts) => __callHost("waitForSelector", alias, [target, opts || {}]),
    title: () => __callHost("title", alias, []),
    url: () => __callHost("url", alias, []),`
		taskMethods = `page: (name) => __getPage(name),`
	}
	return `(async function() {
  let __nextId = 1;
  const __pending = new Map();
  globalThis.__personaResolve = (id, ok, payload) => {
    const p = __pending.get(id);
    if (!p) return;
    __pending.delete(id);
    if (ok) {
      p.resolve(payload);
    } else {
      const err = new Error(payload && payload.message ? payload.message : String(payload || "host error"));
      if (payload && payload.code) err.code = payload.code;
      if (payload && payload.origin) err.origin = payload.origin;
      p.reject(err);
    }
  };
  const __callHost = (op, pageAlias, args) => new Promise((resolve, reject) => {
    const id = __nextId++;
    __pending.set(id, { resolve, reject });
    try {
      globalThis.__personaCdpHost(JSON.stringify({ id: id, op: op, page: pageAlias || "p1", args: args || [] }));
    } catch (e) {
      __pending.delete(id);
      reject(e);
    }
  });
  const __makePage = (alias) => ({
    ` + pageMethods + `
  });
  const __pages = new Map();
  const __getPage = (alias) => {
    const key = String(alias || "p1");
    if (!__pages.has(key)) __pages.set(key, __makePage(key));
    return __pages.get(key);
  };
  const task = {
    ` + taskMethods + `
  };
  const page = task.page("p1");
  const __fn = new (Object.getPrototypeOf(async function () {}).constructor)("task", "page", ` + string(scriptJSON) + `);
  try {
    const value = await __fn(task, page);
    return { value: value === undefined ? null : value };
  } catch (e) {
    return {
      error: String(e && e.message || e),
      code: e && e.code || "",
      origin: e && e.origin || "",
    };
  }
})()`
}
