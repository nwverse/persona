// Runs in an isolated world of every frame: the page cannot see it or change it.
(() => {
  const norm = s => (s || '').replace(/\s+/g, ' ').trim();
  const closed = new Set(); // shadow roots the page keeps to itself, handed in by the recorder
  const roots = () => {
    for (const r of closed) if (!r.host || !r.host.isConnected) closed.delete(r);
    const out = [document, ...closed];
    for (let i = 0; i < out.length; i++) for (const e of out[i].querySelectorAll('*')) if (e.shadowRoot && !closed.has(e.shadowRoot)) out.push(e.shadowRoot);
    return out;
  };
  const visible = e => {
    if (!e.checkVisibility({visibilityProperty: true, opacityProperty: true})) return false;
    const r = e.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  };
  const byText = want => {
    const hits = [];
    for (const root of roots()) for (const e of root.querySelectorAll('*')) {
      if (/^(SCRIPT|STYLE|TEMPLATE|NOSCRIPT|HEAD|TITLE|HTML|BODY)$/.test(e.tagName)) continue;
      const own = e.matches('input[type=button],input[type=submit]') ? e.value
        : e.textContent.length > want.length * 4 + 200 ? '' : e.innerText;
      if (norm(own) === want || norm(e.getAttribute('aria-label')) === want) hits.push(e);
    }
    return hits.filter(e => !hits.some(o => o !== e && e.contains(o)));
  };
  const all = sel => sel.startsWith('text=') ? byText(norm(sel.slice(5))) : roots().flatMap(r => [...r.querySelectorAll(sel)]);
  const shadow = e => e.shadowRoot || [...closed].find(r => r.host === e);
  const hitAt = (x, y) => {
    let e = document.elementFromPoint(x, y);
    while (e && shadow(e)) {
      const inner = shadow(e).elementFromPoint(x, y);
      if (!inner || inner === e) break;
      e = inner;
    }
    return e;
  };
  // What the person watching sees. On a phone a page can be wider than the screen and is then shown smaller.
  const view = () => { const v = visualViewport; return {l: v.offsetLeft, t: v.offsetTop, r: v.offsetLeft + v.width, b: v.offsetTop + v.height, k: v.scale}; };
  const inside = (outer, e) => {
    for (; e; e = e.parentNode || e.host) if (e === outer) return true;
    return false;
  };
  // A bar that stays put while the page scrolls: scrolling brings the element out from under it.
  const bar = (c, e) => {
    for (; c && c !== document.body && !inside(c, e); c = c.parentElement || c.getRootNode().host)
      if (/^(fixed|sticky)$/.test(getComputedStyle(c).position)) return true;
    return false;
  };
  const name = e => e ? e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') : '别的内容';
  const pick = (sel, nth) => {
    const found = all(sel), shown = found.filter(visible);
    if (!found.length) return {state: 'none'};
    if (!shown.length) return {state: 'hidden'};
    if (!nth && shown.length > 1) return {state: 'many', count: shown.length};
    if (nth > shown.length) return {state: 'few', count: shown.length};
    return {state: 'ok', e: shown[(nth || 1) - 1]};
  };
  let scrolls = 0;
  document.addEventListener('scroll', () => scrolls++, {capture: true, passive: true});
  globalThis.__dr = {
    find(sel, nth) {
      let p;
      try { p = pick(sel, nth); } catch (err) { return {state: 'bad', by: String(err.message)}; }
      if (p.state !== 'ok') return p;
      const e = p.e, r = e.getBoundingClientRect(), v = view();
      const l = Math.max(v.l, r.left), t = Math.max(v.t, r.top), rt = Math.min(v.r, r.right), b = Math.min(v.b, r.bottom);
      const whole = r.width * r.height, seen = Math.max(0, rt - l) * Math.max(0, b - t);
      const cx = (l + rt) / 2, cy = (t + b) / 2;
      const out = {state: 'ok', left: r.left, top: r.top, x: cx, y: cy, seenX: (cx - v.l) * v.k, seenY: (cy - v.t) * v.k, off: seen < Math.min(whole, (v.r - v.l) * (v.b - v.t)) * .5};
      if (e.matches(':disabled') || e.closest('[aria-disabled=true]')) out.disabled = true;
      if (!out.off) {
        const hit = hitAt(cx, cy), label = hit && hit.closest && hit.closest('label');
        if (!inside(e, hit) && !(label && label.control === e)) {
          out.by = name(hit);
          out.under = bar(hit, e);
        }
        out.partly = [t + (b - t) * .1, b - (b - t) * .1].some(y => { const h = hitAt(cx, y); return !inside(e, h) && bar(h, e); });
      }
      return out;
    },
    has(sel) { try { const s = pick(sel, 1).state; return {state: s}; } catch (err) { return {state: 'bad', by: String(err.message)}; } },
    show(sel, nth) { pick(sel, nth).e?.scrollIntoView({block: 'center', behavior: 'smooth'}); },
    focused(sel, nth) {
      let a = document.activeElement;
      while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement;
      const e = pick(sel, nth).e;
      return !!e && !!a && a !== document.body && (inside(e, a) || inside(a, e)) &&
        (a.isContentEditable || (a.matches('input,textarea') && !a.readOnly && !a.disabled));
    },
    select(sel, nth) { const e = pick(sel, nth).e; if (e.select) e.select(); else getSelection().selectAllChildren(e); },
    value(sel, nth) { const e = pick(sel, nth).e; return e ? (e.value ?? e.innerText) : null; },
    adopt(root) { closed.add(root); },
    scrolls() { return scrolls; },
    zoom() { return visualViewport.scale; },
    ready() { return document.readyState === 'complete' && document.fonts.status === 'loaded'; },
    // The text inside the window, one line per block, so a word split over several elements stays whole. full also
    // reads what style sheets add, which is too slow to do all the time.
    text(full) {
      const lines = [];
      let line = '', block = null, opaque = 0;
      const v = view();
      const on = r => r.width > 0 && r.height > 0 && r.right > v.l && r.bottom > v.t && r.left < v.r && r.top < v.b;
      const blockOf = e => { while (e && e.parentElement && getComputedStyle(e).display.startsWith('inline')) e = e.parentElement; return e; };
      const put = (b, s) => { if (b !== block) { lines.push(line); line = ''; block = b; } line += s; };
      const generated = (e, which) => {
        const s = getComputedStyle(e, which);
        if (which && (s.content === 'none' || s.content === 'normal')) return;
        if (/url\(|image-set\(/.test(s.backgroundImage + s.borderImageSource + (which ? s.content : ''))) opaque++;
        if (!which || s.visibility !== 'visible' || s.display === 'none') return;
        const said = (s.content.match(/"(?:[^"\\]|\\.)*"|attr\([^)]*\)/g) || []).map(c =>
          c[0] === '"' ? c.slice(1, -1).replace(/\\(.)/g, '$1') : e.getAttribute(c.slice(5, -1).trim().split(/[\s,]/)[0]) || '').join('');
        if (said.trim()) lines.push(said.replace(/\s+/g, ' '));
      };
      for (const root of roots()) {
        const w = document.createTreeWalker(root === document ? document.documentElement : root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
        for (let n = w.nextNode(); n; n = w.nextNode()) {
          if (n.nodeType === 3) {
            const p = n.parentElement;
            if (!n.data.trim()) { if (line && !line.endsWith(' ')) line += ' '; continue; }
            if (!p || /^(SCRIPT|STYLE|NOSCRIPT|TEXTAREA|OPTION|TITLE)$/.test(p.tagName) || !p.checkVisibility({visibilityProperty: true, opacityProperty: true})) continue;
            const range = document.createRange();
            range.selectNodeContents(n);
            if ([...range.getClientRects()].some(on)) put(blockOf(p), n.data.replace(/\s+/g, ' '));
            continue;
          }
          if (full) {
            const r = n.getBoundingClientRect();
            if (on(r) && visible(n)) {
              if (r.width * r.height > 4000) generated(n, null);
              generated(n, '::before'); generated(n, '::after');
            }
          }
          if (/^(INPUT|TEXTAREA|SELECT)$/.test(n.tagName)) {
            if (n.type !== 'password' && n.type !== 'hidden' && visible(n) && on(n.getBoundingClientRect()))
              put(n, n.tagName === 'SELECT' ? (n.selectedOptions[0]?.text || '') : (n.value || n.placeholder || ''));
          } else if (/^(IMG|CANVAS|VIDEO|EMBED|OBJECT)$/.test(n.tagName)) {
            const r = n.getBoundingClientRect();
            if (visible(n) && on(r) && r.width * r.height > 4000) opaque++;
          }
        }
      }
      lines.push(line);
      return {text: lines.join('\n'), opaque};
    },
  };
})()
