// Pure helpers for the Atlas-like page annotation mode: describing the annotated
// element, normalizing a drag rectangle, and building the delivered text block.
// Same no-ESM-export / globalThis-install convention as url-rules.js so one
// implementation serves both the classic content script and node:test.
(function installPersonaAnnotationLogic(root) {
  function clamp(n, min, max) {
    return Math.min(max, Math.max(min, n));
  }

  /** Normalizes two drag points into a positive viewport rectangle. */
  function normalizeRect(start, end, viewportWidth, viewportHeight) {
    const x1 = Number(start?.x) || 0;
    const y1 = Number(start?.y) || 0;
    const x2 = Number(end?.x) || 0;
    const y2 = Number(end?.y) || 0;
    const x = clamp(Math.min(x1, x2), 0, viewportWidth);
    const y = clamp(Math.min(y1, y2), 0, viewportHeight);
    const right = clamp(Math.max(x1, x2), 0, viewportWidth);
    const bottom = clamp(Math.max(y1, y2), 0, viewportHeight);
    return { x, y, width: right - x, height: bottom - y };
  }

  function isUsefulRect(rect, minPx = 6) {
    return Boolean(rect) && rect.width >= minPx && rect.height >= minPx;
  }

  function cleanText(raw, max = 160) {
    const s = String(raw ?? "").replace(/\s+/g, " ").trim();
    return s.length > max ? `${s.slice(0, max)}…` : s;
  }

  function safeClassList(el, maxClasses = 6) {
    try {
      return [...(el.classList || [])].filter(Boolean).slice(0, maxClasses).join(".");
    } catch {
      return "";
    }
  }

  function cssEscape(value) {
    try {
      return root.CSS && typeof root.CSS.escape === "function" ? root.CSS.escape(value) : String(value);
    } catch {
      return String(value);
    }
  }

  /** A short, stable-ish CSS descriptor for the annotated element. */
  function cssSelectorFor(el) {
    if (!el || el.nodeType !== 1) return "";
    const parts = [];
    let node = el;
    let depth = 0;
    while (node && node.nodeType === 1 && depth < 4) {
      let part = node.tagName.toLowerCase();
      if (node.id) {
        part += `#${cssEscape(node.id)}`;
        parts.unshift(part);
        break;
      }
      const cls = safeClassList(node, 2);
      if (cls) part += `.${cls.split(".").map(cssEscape).join(".")}`;
      const parent = node.parentElement;
      if (parent) {
        const sameTag = [...parent.children].filter((c) => c.tagName === node.tagName);
        if (sameTag.length > 1) part += `:nth-of-type(${[...parent.children].indexOf(node) + 1})`;
      }
      parts.unshift(part);
      node = node.parentElement;
      depth += 1;
    }
    return parts.join(" > ");
  }

  /** Extracts non-sensitive identifying information about a clicked element. */
  function describeElement(el, rect) {
    if (!el || el.nodeType !== 1) return null;
    const r = rect || (() => {
      try {
        const b = el.getBoundingClientRect();
        return { x: Math.round(b.x), y: Math.round(b.y), width: Math.round(b.width), height: Math.round(b.height) };
      } catch {
        return null;
      }
    })();
    const info = {
      tag: el.tagName ? el.tagName.toLowerCase() : "",
      id: typeof el.id === "string" ? el.id : "",
      classes: safeClassList(el),
      role: el.getAttribute?.("role") || "",
      ariaLabel: el.getAttribute?.("aria-label") || "",
      name: el.getAttribute?.("name") || "",
      type: el.getAttribute?.("type") || "",
      href: "",
      selector: "",
      text: cleanText(el.innerText || el.textContent || el.getAttribute?.("alt") || el.getAttribute?.("title") || ""),
      rect: r ? { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) } : null,
    };
    if (info.tag === "a" && el.href) {
      try { info.href = new URL(el.href, root.location?.href).href; } catch { info.href = ""; }
    }
    info.selector = cssSelectorFor(el);
    return info;
  }

  function escapeAttr(value) {
    return String(value ?? "")
      .replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  }

  /** Builds the <persona-context> annotation block plus the user's comment. */
  function formatAnnotationMessage({ title = "", url = "", comment = "", target = null, kind = "element" }) {
    const lines = [];
    lines.push(`<persona-context kind="annotation" title="${escapeAttr(String(title).replace(/[\r\n]+/g, " ").trim())}" url="${escapeAttr(url)}">`);
    lines.push(`Annotation target: ${kind === "region" ? "dragged region" : "clicked element"}`);
    if (target?.rect) {
      const r = target.rect;
      lines.push(`Viewport rect: x=${r.x}, y=${r.y}, width=${r.width}, height=${r.height} (CSS px)`);
    }
    if (kind === "element" && target) {
      if (target.tag) lines.push(`Element: <${target.tag}>${target.id ? ` id="${target.id}"` : ""}${target.classes ? ` class="${target.classes}"` : ""}`);
      if (target.role) lines.push(`Role: ${target.role}`);
      if (target.ariaLabel) lines.push(`Aria-label: ${target.ariaLabel}`);
      if (target.name) lines.push(`Name: ${target.name}`);
      if (target.type) lines.push(`Type: ${target.type}`);
      if (target.href) lines.push(`Href: ${target.href}`);
      if (target.selector) lines.push(`Selector: ${target.selector}`);
      if (target.text) lines.push(`Visible text: ${target.text}`);
    }
    lines.push("</persona-context>");
    const body = String(comment ?? "").trim();
    return body ? `${lines.join("\n")}\n\n${body}` : lines.join("\n");
  }

  root.PersonaAnnotationLogic = {
    normalizeRect,
    isUsefulRect,
    cleanText,
    cssSelectorFor,
    describeElement,
    formatAnnotationMessage,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
