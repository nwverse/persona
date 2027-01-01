// Runs in an isolated world of every frame: the page cannot see it or change it.
(() => {
  const norm = s => (s || '').replace(/\s+/g, ' ').trim();
  const roots = () => {
    const out = [document];
    for (let i = 0; i < out.length; i++) for (const e of out[i].querySelectorAll('*')) if (e.shadowRoot) out.push(e.shadowRoot);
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
  const hitAt = (x, y) => {
    let e = document.elementFromPoint(x, y);
    while (e && e.shadowRoot) {
      const inner = e.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === e) break;
      e = inner;
    }
    return e;
  };
  const inside = (outer, e) => {
    for (; e; e = e.parentNode || e.host) if (e === outer) return true;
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
      const e = p.e, r = e.getBoundingClientRect();
      const l = Math.max(0, r.left), t = Math.max(0, r.top), rt = Math.min(innerWidth, r.right), b = Math.min(innerHeight, r.bottom);
      const whole = r.width * r.height, seen = Math.max(0, rt - l) * Math.max(0, b - t);
      const out = {state: 'ok', left: r.left, top: r.top, x: (l + rt) / 2, y: (t + b) / 2, off: seen < Math.min(whole, innerWidth * innerHeight) * .5};
      if (e.matches(':disabled') || e.closest('[aria-disabled=true]')) out.disabled = true;
      if (!out.off) {
        const hit = hitAt(out.x, out.y), label = hit && hit.closest && hit.closest('label');
        if (!inside(e, hit) && !(label && label.control === e)) out.by = name(hit);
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
    password(sel, nth) { return pick(sel, nth).e?.type === 'password'; },
    scrolls() { return scrolls; },
    ready() { return document.readyState === 'complete' && document.fonts.status === 'loaded'; },
    // The text inside the window, one line per block, so a word split over several elements stays whole.
    text() {
      const lines = [];
      let line = '', block = null, opaque = 0;
      const on = r => r.width > 0 && r.height > 0 && r.right > 0 && r.bottom > 0 && r.left < innerWidth && r.top < innerHeight;
      const blockOf = e => { while (e && e.parentElement && getComputedStyle(e).display.startsWith('inline')) e = e.parentElement; return e; };
      const put = (b, s) => { if (b !== block) { lines.push(line); line = ''; block = b; } line += s; };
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
          } else if (/^(INPUT|TEXTAREA|SELECT)$/.test(n.tagName)) {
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
