// Atlas-like page annotation mode. Loaded before content.js; exposes
// globalThis.__personaStartAnnotation which content.js's command message calls.
// Isolated Shadow DOM overlay: click an element to describe it, or drag a region;
// hold Space to temporarily interact with the page; crops captureVisibleTab and
// sends {text <persona-context kind="annotation">, images:[{mime,data}]} via background.
(() => {
  if (globalThis.__personaAnnotationLoaded) return;
  globalThis.__personaAnnotationLoaded = true;

  const logic = () => globalThis.PersonaAnnotationLogic;
  let host = null;
  let shadow = null;
  let active = false;
  let spaceDown = false;
  let drag = null;
  let lastTarget = null;
  let lastKind = "element";
  let lastRect = null;

  function i18n(key, fallback) {
    try {
      return chrome.i18n.getMessage(key) || fallback;
    } catch {
      return fallback;
    }
  }

  const CSS = `
  :host{all:initial}
  .veil{position:fixed;inset:0;z-index:2147483646;cursor:crosshair;background:rgba(17,24,39,.06);pointer-events:none}
  .veil.passthrough{background:transparent}
  .bar,.composer{pointer-events:auto}
  .hit{position:fixed;z-index:2147483646;pointer-events:none;border:2px solid #3b82f6;background:rgba(59,130,246,.14);border-radius:4px}
  .region{position:fixed;z-index:2147483646;pointer-events:none;border:2px dashed #2563eb;background:rgba(37,99,235,.16)}
  .bar{position:fixed;top:14px;left:50%;transform:translateX(-50%);z-index:2147483647;display:flex;gap:8px;align-items:center;
       background:#111827;color:#fff;font:500 13px/1.3 system-ui,sans-serif;padding:8px 12px;border-radius:999px;box-shadow:0 8px 24px rgba(0,0,0,.3)}
  .bar button{border:0;border-radius:999px;padding:5px 12px;font:600 12.5px system-ui;cursor:pointer}
  .bar .primary{background:#fff;color:#111827}.bar .ghost{background:rgba(255,255,255,.16);color:#fff}
  .composer{position:fixed;z-index:2147483647;width:min(360px,calc(100vw - 24px));background:#fff;color:#111827;border:1px solid rgba(0,0,0,.14);
       border-radius:14px;box-shadow:0 16px 44px rgba(0,0,0,.28);padding:12px;display:flex;flex-direction:column;gap:9px;font:13px/1.45 system-ui,sans-serif}
  .composer h4{margin:0;font-size:13.5px;font-weight:700}
  .composer img{width:100%;max-height:190px;object-fit:contain;border-radius:9px;border:1px solid rgba(0,0,0,.1);background:#f5f5f7}
  .composer textarea{width:100%;min-height:64px;resize:vertical;border:1px solid rgba(0,0,0,.16);border-radius:10px;padding:8px 10px;font:inherit;outline:none}
  .meta{font-size:11.5px;color:#52525b;max-height:64px;overflow:auto;word-break:break-all}
  .row{display:flex;justify-content:flex-end;gap:8px}
  .row button{height:30px;padding:0 13px;border-radius:8px;border:1px solid rgba(0,0,0,.16);background:#fff;cursor:pointer;font-weight:600}
  .row .send{background:#111827;color:#fff;border-color:#111827}
  .err{color:#b91c1c;font-size:12px}
  `;

  function ensureHost() {
    if (host) return;
    host = document.createElement("div");
    host.id = "persona-annotation-host";
    shadow = host.attachShadow({ mode: "open" });
    const style = document.createElement("style");
    style.textContent = CSS;
    shadow.appendChild(style);
    (document.documentElement || document.body).appendChild(host);
  }

  function removeHost() {
    host?.remove();
    host = null;
    shadow = null;
  }

  function setHit(rect) {
    let el = shadow.querySelector(".hit");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "hit";
      shadow.appendChild(el);
    }
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function setRegion(rect) {
    let el = shadow.querySelector(".region");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "region";
      shadow.appendChild(el);
    }
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function eventPoint(e) {
    return { x: e.clientX, y: e.clientY };
  }

  function onMove(e) {
    if (spaceDown) return;
    if (drag) {
      const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
      setRegion(rect);
      drag.rect = rect;
      return;
    }
    const el = document.elementFromPoint(e.clientX, e.clientY);
    if (el && !host.contains(el)) {
      lastTarget = el;
      setHit(el.getBoundingClientRect());
    }
  }

  function onDown(e) {
    if (spaceDown || e.button !== 0) return;
    if (e.composedPath().some((n) => n === host)) return;
    e.preventDefault();
    e.stopPropagation();
    drag = { start: eventPoint(e), rect: null };
  }

  function onUp(e) {
    if (spaceDown || !drag) return;
    e.preventDefault();
    e.stopPropagation();
    const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
    setRegion(null);
    setHit(null);
    drag = null;
    if (logic().isUsefulRect(rect)) {
      lastKind = "region";
      lastRect = rect;
      lastTarget = null;
      void captureAndCompose(rect, null);
      return;
    }
    // Treat as a click: annotate the hovered element.
    const el = document.elementFromPoint(e.clientX, e.clientY);
    if (el && !host.contains(el)) {
      lastKind = "element";
      lastTarget = el;
      const r = el.getBoundingClientRect();
      lastRect = { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) };
      void captureAndCompose(lastRect, el);
    }
  }

  function onKeyDown(e) {
    if (e.code === "Space" && !isTyping(e.target)) {
      spaceDown = true;
      shadow.querySelector(".veil")?.classList.add("passthrough");
    }
    if (e.key === "Escape") stopAnnotation();
  }
  function onKeyUp(e) {
    if (e.code === "Space") {
      spaceDown = false;
      shadow.querySelector(".veil")?.classList.remove("passthrough");
    }
  }
  function isTyping(t) {
    return t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable);
  }

  function startAnnotation() {
    if (active) return;
    if (typeof chrome === "undefined" || !chrome.runtime?.id || !logic()) return;
    active = true;
    ensureHost();
    const veil = document.createElement("div");
    veil.className = "veil";
    shadow.appendChild(veil);

    const bar = document.createElement("div");
    bar.className = "bar";
    bar.innerHTML = `<span>${i18n("annotationBarHint", "Click an element or drag a region · hold Space to use the page · Esc to exit")}</span>`;
    const cancel = document.createElement("button");
    cancel.className = "ghost";
    cancel.textContent = i18n("annotationCancel", "Exit");
    cancel.addEventListener("click", stopAnnotation);
    bar.appendChild(cancel);
    shadow.appendChild(bar);

    document.addEventListener("mousemove", onMove, true);
    document.addEventListener("mousedown", onDown, true);
    document.addEventListener("mouseup", onUp, true);
    document.addEventListener("keydown", onKeyDown, true);
    document.addEventListener("keyup", onKeyUp, true);
  }

  function stopAnnotation() {
    active = false;
    document.removeEventListener("mousemove", onMove, true);
    document.removeEventListener("mousedown", onDown, true);
    document.removeEventListener("mouseup", onUp, true);
    document.removeEventListener("keydown", onKeyDown, true);
    document.removeEventListener("keyup", onKeyUp, true);
    removeHost();
  }

  function requestScreenshot() {
    // Never block the composer on capture: captureVisibleTab can fail or, on a
    // background/CDP-driven tab, not respond. Resolve null after a short timeout.
    return new Promise((resolve) => {
      let settled = false;
      const done = (v) => { if (!settled) { settled = true; resolve(v); } };
      const timer = setTimeout(() => done(null), 2500);
      try {
        chrome.runtime.sendMessage({ type: "persona.captureScreenshot" }, (res) => {
          clearTimeout(timer);
          if (chrome.runtime.lastError || !res?.ok) done(null);
          else done(res.dataUrl);
        });
      } catch {
        clearTimeout(timer);
        done(null);
      }
    });
  }

  function loadImage(src) {
    return new Promise((resolve, reject) => {
      const img = new Image();
      img.onload = () => resolve(img);
      img.onerror = reject;
      img.src = src;
    });
  }

  // captureVisibleTab is in device pixels; scale the CSS-pixel rect by devicePixelRatio.
  async function cropScreenshot(dataUrl, rect) {
    if (!dataUrl || !rect) return null;
    try {
      const img = await loadImage(dataUrl);
      const dpr = globalThis.devicePixelRatio || 1;
      const sx = Math.max(0, Math.round(rect.x * dpr));
      const sy = Math.max(0, Math.round(rect.y * dpr));
      const sw = Math.min(img.width - sx, Math.max(1, Math.round(rect.width * dpr)));
      const sh = Math.min(img.height - sy, Math.max(1, Math.round(rect.height * dpr)));
      const canvas = document.createElement("canvas");
      canvas.width = sw;
      canvas.height = sh;
      canvas.getContext("2d").drawImage(img, sx, sy, sw, sh, 0, 0, sw, sh);
      // Cap payload size for the hub JSON image contract.
      return { mime: "image/jpeg", dataUrl: canvas.toDataURL("image/jpeg", 0.82) };
    } catch {
      return null;
    }
  }

  function base64FromDataUrl(dataUrl) {
    const i = dataUrl.indexOf(",");
    return i >= 0 ? dataUrl.slice(i + 1) : "";
  }

  async function captureAndCompose(rect, el) {
    const target = el ? logic().describeElement(el, rect) : { rect };
    const kind = el ? "element" : "region";
    // Open the composer immediately with element/region metadata; attach the
    // cropped screenshot asynchronously so a slow/failed capture never blocks note-taking.
    const shotPromise = (async () => {
      const veil = shadow?.querySelector(".veil");
      const bar = shadow?.querySelector(".bar");
      if (veil) veil.style.visibility = "hidden";
      if (bar) bar.style.visibility = "hidden";
      await new Promise((r) => setTimeout(r, 60));
      const full = await requestScreenshot();
      const shot = await cropScreenshot(full, rect);
      if (veil) veil.style.visibility = "";
      if (bar) bar.style.visibility = "";
      return shot;
    })();
    openComposer({ target, rect, kind, shot: null, shotPromise });
  }

  function openComposer({ target, kind, shot, shotPromise }) {
    // Replace any prior composer.
    shadow?.querySelector(".composer")?.remove();
    const box = document.createElement("div");
    box.className = "composer";
    box.setAttribute("data-persona-role", "annotation-composer");
    const title = i18n("annotationComposerTitle", "Send annotation to Persona");
    const meta = kind === "element" && target?.selector ? target.selector
      : kind === "element" && target?.tag ? `<${target.tag}>`
      : `region ${target?.rect?.width || 0}×${target?.rect?.height || 0}`;
    box.innerHTML = `
      <h4></h4>
      ${shot ? '<img alt="annotation crop" />' : ""}
      <div class="meta"></div>
      <textarea placeholder="${i18n("annotationPlaceholder", "Add a note about this annotation…")}"></textarea>
      <div class="err" hidden></div>
      <div class="row">
        <button type="button" class="cancel">${i18n("annotationCancel2", "Cancel")}</button>
        <button type="button" class="send">${i18n("annotationSend", "Send")}</button>
      </div>`;
    box.querySelector("h4").textContent = title;
    box.querySelector(".meta").textContent = meta;
    let resolvedShot = shot || null;
    if (resolvedShot) {
      const img = box.querySelector("img");
      if (img) img.src = resolvedShot.dataUrl;
    }
    // Attach the crop whenever capture finishes; send awaits it if still pending.
    if (shotPromise) {
      shotPromise.then((s) => {
        resolvedShot = s;
        if (s && box.isConnected && !box.querySelector("img")) {
          const img = document.createElement("img");
          img.alt = "annotation crop";
          img.src = s.dataUrl;
          box.insertBefore(img, box.querySelector(".meta"));
        }
      }).catch(() => {});
    }
    const ta = box.querySelector("textarea");
    const err = box.querySelector(".err");
    const placeNear = () => {
      const vw = innerWidth, vh = innerHeight;
      const w = 360, h = 300;
      let left = Math.min(Math.max(12, (lastRect?.x ?? vw / 2) + 12), vw - w - 12);
      let top = Math.min(Math.max(70, (lastRect?.y ?? 120) + (lastRect?.height ?? 0) + 12), vh - h - 12);
      box.style.left = `${left}px`; box.style.top = `${top}px`;
    };
    placeNear();
    shadow.appendChild(box);
    setTimeout(() => ta.focus(), 30);

    box.querySelector(".cancel").addEventListener("click", () => { box.remove(); stopAnnotation(); });
    box.querySelector(".send").addEventListener("click", async () => {
      const sendBtn = box.querySelector(".send");
      sendBtn.disabled = true;
      // If the user sends before the crop resolves, wait briefly for it (it has its own timeout).
      if (!resolvedShot && shotPromise) {
        try { resolvedShot = await Promise.race([shotPromise, new Promise((r) => setTimeout(() => r(null), 2600))]); } catch { resolvedShot = null; }
      }
      const text = logic().formatAnnotationMessage({
        title: document.title, url: location.href, comment: ta.value, target, kind,
      });
      const images = resolvedShot ? [{ mime: resolvedShot.mime, data: base64FromDataUrl(resolvedShot.dataUrl) }] : undefined;
      const res = await new Promise((resolve) => {
        try {
          chrome.runtime.sendMessage({ type: "persona.sendComment", text, images, clientMsgId: undefined }, (r) => {
            if (chrome.runtime.lastError) resolve({ ok: false, error: chrome.runtime.lastError.message });
            else resolve(r || { ok: false, error: "no response" });
          });
        } catch (e) { resolve({ ok: false, error: String(e?.message || e) }); }
      });
      if (res?.ok) {
        box.remove();
        stopAnnotation();
        // Reuse content.js toast if its host exists; otherwise transient bar text.
        try { globalThis.dispatchEvent(new CustomEvent("persona:annotation-sent")); } catch { /* noop */ }
      } else {
        sendBtn.disabled = false;
        err.hidden = false;
        err.textContent = res?.error || i18n("annotationSendFailed", "Couldn't send annotation");
      }
    });
    ta.addEventListener("keydown", (e) => {
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") box.querySelector(".send").click();
      if (e.key === "Escape") { box.remove(); stopAnnotation(); }
    });
  }

  globalThis.__personaStartAnnotation = startAnnotation;
})();
