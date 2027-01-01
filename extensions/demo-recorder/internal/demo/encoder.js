// Runs in a blank page of the same browser: draws the frames with captions, cursor and keys, encodes them, and
// plays the finished file back to check it.
(() => {
  const FONT = {
    zh: '"PingFang SC","Noto Sans CJK SC","Noto Sans SC","Source Han Sans SC","WenQuanYi Micro Hei","Microsoft YaHei",system-ui,sans-serif',
    ja: '"Hiragino Sans","Noto Sans CJK JP","Noto Sans JP","Noto Sans CJK SC","Noto Sans SC",system-ui,sans-serif',
    en: 'system-ui,"Helvetica Neue",Arial,"PingFang SC","Noto Sans CJK SC","Noto Sans SC",sans-serif',
  };
  const b64 = u8 => { let s = ''; for (let i = 0; i < u8.length; i += 0x8000) s += String.fromCharCode(...u8.subarray(i, i + 0x8000)); return btoa(s); };
  const un64 = s => Uint8Array.from(atob(s), c => c.charCodeAt(0));
  let C, canvas, g, encoder, lastKey, chunks, config, failure, image, thumbs, small;

  const font = (px, weight = 500) => `${weight} ${px * C.scale}px ${FONT[C.lang]}`;
  // Two lines at most. Latin words stay whole; closing punctuation does not start a line.
  const wrap = text => {
    g.font = font(26);
    const units = text.match(/[\x21-\x7e\u00c0-\u024f]+\s*|./gu) || [], lines = [''], max = (C.width - 200) * C.scale;
    for (const u of units) {
      const last = lines.length - 1;
      if (lines[last] && g.measureText((lines[last] + u).trimEnd()).width > max && !/^[，。、！？；：」』）》…,.!?;:)]/.test(u)) lines.push(u.trimStart());
      else lines[last] += u;
    }
    const fits = lines.length <= 2 && lines.every(l => g.measureText(l.trimEnd()).width <= max + 40 * C.scale);
    return {lines, fits};
  };
  const pill = (text, x, y, px) => {
    g.font = font(px, 600);
    const w = g.measureText(text).width, h = px * 1.9 * C.scale, pad = px * .8 * C.scale;
    g.fillStyle = 'rgba(15,23,42,.9)';
    g.beginPath(); g.roundRect(x, y, w + 2 * pad, h, h * .22); g.fill();
    g.strokeStyle = 'rgba(255,255,255,.35)'; g.lineWidth = C.scale; g.stroke();
    g.fillStyle = '#fff'; g.textAlign = 'left'; g.textBaseline = 'middle';
    g.fillText(text, x + pad, y + h / 2);
    return w + 2 * pad;
  };
  const cursorAt = t => {
    let x = C.width / 2, y = C.height * .6;
    for (const m of C.moves) {
      if (t < m.t) break;
      const p = Math.min(1, (t - m.t) / m.d), e = p * p * (3 - 2 * p);
      x = m.x0 + (m.x1 - m.x0) * e; y = m.y0 + (m.y1 - m.y0) * e;
    }
    return [x, y];
  };
  const draw = t => {
    const s = C.scale, W = canvas.width, P = C.height * s, H = canvas.height, dark = C.theme === 'dark';
    g.drawImage(image, 0, 0, W, P);
    for (const c of C.clicks) {
      const p = (t - c.t) / .6;
      if (p < 0 || p > 1) continue;
      g.beginPath(); g.arc(c.x * s, c.y * s, (10 + 26 * p) * s, 0, 7);
      g.fillStyle = `rgba(37,99,235,${.28 * (1 - p)})`; g.fill();
      g.strokeStyle = `rgba(37,99,235,${1 - p})`; g.lineWidth = 3 * s; g.stroke();
    }
    const [x, y] = cursorAt(t);
    g.save(); g.translate(x * s, y * s); g.scale(s * 1.25, s * 1.25);
    g.beginPath();
    [[0, 0], [0, 17], [4, 13.2], [6.7, 19.4], [9.4, 18.2], [6.8, 12.2], [12.2, 12.2]].forEach(([a, b], i) => i ? g.lineTo(a, b) : g.moveTo(a, b));
    g.closePath(); g.lineJoin = 'round'; g.strokeStyle = '#fff'; g.lineWidth = 2.6; g.stroke(); g.fillStyle = '#111827'; g.fill();
    g.restore();
    const k = C.keys.find(k => t >= k.t && t < k.t + k.d);
    if (k) {
      g.font = font(20, 600);
      const gap = 8 * s, w = k.labels.reduce((a, l) => a + g.measureText(l).width + 32 * s, 0) + gap * (k.labels.length - 1);
      let at = (W - w) / 2;
      for (const l of k.labels) at += pill(l, at, P - 58 * s, 20) + gap;
    }
    g.fillStyle = dark ? '#0b1220' : '#f1f5f9'; g.fillRect(0, P, W, H - P);
    g.fillStyle = dark ? '#334155' : '#cbd5e1'; g.fillRect(0, P, W, s);
    let cur = C.captions[0];
    for (const c of C.captions) if (t >= c.t) cur = c;
    g.fillStyle = dark ? '#94a3b8' : '#64748b'; g.font = font(15); g.textAlign = 'right'; g.textBaseline = 'middle';
    g.fillText(`${cur.n} / ${C.total}`, W - 24 * s, P + (H - P) / 2);
    const {lines} = wrap(cur.text);
    g.fillStyle = dark ? '#f8fafc' : '#0f172a'; g.font = font(26); g.textAlign = 'center';
    lines.forEach((l, i) => g.fillText(l.trim(), W / 2, P + (H - P) / 2 + (i - (lines.length - 1) / 2) * 36 * s));
  };
  const thumb = src => { small.drawImage(src, 0, 0, 48, 32); return small.getImageData(0, 0, 48, 32).data; };

  globalThis.__enc = {
    init(c) {
      C = c;
      canvas = new OffscreenCanvas(C.width * C.scale, (C.height + C.strip) * C.scale);
      g = canvas.getContext('2d', {alpha: false, willReadFrequently: true});
      small = new OffscreenCanvas(48, 32).getContext('2d', {willReadFrequently: true});
    },
    // Characters without a glyph all draw the same box; so does a code point that no font has.
    missing(text) {
      const c = new OffscreenCanvas(40, 40).getContext('2d', {willReadFrequently: true});
      const bits = ch => { c.fillStyle = '#fff'; c.fillRect(0, 0, 40, 40); c.fillStyle = '#000'; c.font = `28px ${FONT[C.lang]}`; c.textBaseline = 'top'; c.fillText(ch, 4, 4); return c.getImageData(0, 0, 40, 40).data.join(); };
      const none = new Set([bits('\u0378'), bits('\uffff'), bits('\u{10fffd}'), bits(' ')]);
      const seen = new Map(), bad = new Set();
      for (const ch of new Set(text)) {
        if (/[\s\u200b-\u200f\ufe0f]/.test(ch)) continue;
        const b = bits(ch);
        if (none.has(b)) bad.add(ch);
        if (/\p{Script=Han}/u.test(ch)) { if (seen.has(b)) { bad.add(ch); bad.add(seen.get(b)); } else seen.set(b, ch); }
      }
      return [...bad].join('');
    },
    fits(text) { return wrap(text).fits; },
    async codec(only) {
      if (typeof VideoEncoder === 'undefined') return null;
      const base = {width: canvas.width, height: canvas.height, framerate: C.fps, bitrate: 1e6};
      for (const [name, codec, extra] of [['h264', 'avc1.640032', {avc: {format: 'avc'}}], ['h264', 'avc1.4d0032', {avc: {format: 'avc'}}], ['vp9', 'vp09.00.50.08', {}]]) {
        if (only && only !== name) continue;
        const r = await VideoEncoder.isConfigSupported({...base, codec, ...extra}).catch(() => null);
        if (r && r.supported) { config = {...base, codec, ...extra}; return {name, codec}; }
      }
      return null;
    },
    timeline(t) { Object.assign(C, t); },
    start(bitrate) {
      lastKey = -1e9; chunks = []; thumbs = new Map(); failure = null; config.description = null; config.colorSpace = null;
      const {description, colorSpace, ...cfg} = config;
      encoder = new VideoEncoder({
        output(c, meta) {
          const d = new Uint8Array(c.byteLength); c.copyTo(d);
          chunks.push({n: Math.round(c.timestamp * C.fps / 1e6), key: c.type === 'key', data: b64(d)});
          if (meta?.decoderConfig?.colorSpace) config.colorSpace = meta.decoderConfig.colorSpace.toJSON?.() ?? meta.decoderConfig.colorSpace;
          if (meta?.decoderConfig?.description) { const x = meta.decoderConfig.description; config.description = b64(new Uint8Array(x.buffer || x, x.byteOffset || 0, x.byteLength)); }
        },
        error(e) { failure = String(e); },
      });
      encoder.configure({...cfg, bitrate, latencyMode: 'quality', bitrateMode: 'variable'});
    },
    async frames(jpeg, from, to, marks, refresh) {
      if (jpeg) { image?.close(); image = await createImageBitmap(new Blob([un64(jpeg)], {type: 'image/jpeg'})); }
      for (let n = from; n < to; n++) {
        if (failure) throw new Error(failure);
        draw(n / C.fps);
        if (marks.includes(n)) thumbs.set(n, thumb(canvas).slice());
        const f = new VideoFrame(canvas, {timestamp: Math.round(n * 1e6 / C.fps), duration: Math.round(1e6 / C.fps)});
        const keyFrame = n - lastKey >= 2 * C.fps || (refresh && n === from);
        if (keyFrame) lastKey = n;
        encoder.encode(f, {keyFrame});
        f.close();
        while (encoder.encodeQueueSize > 6 && !failure) await new Promise(r => { encoder.addEventListener('dequeue', r, {once: true}); setTimeout(r, 200); });
      }
      return chunks.splice(0);
    },
    async finish() {
      await encoder.flush(); encoder.close();
      if (failure) throw new Error(failure);
      return {chunks: chunks.splice(0), description: config.description || '', color: config.colorSpace};
    },
    // Decode the finished file and compare each marked frame with what was drawn; the sheet comes from the file too.
    async verify(file, mime, marks, labels, title) {
      const v = document.createElement('video');
      v.muted = true; v.preload = 'auto';
      const once = (name, ms) => new Promise((ok, no) => {
        const t = setTimeout(() => no(new Error('timeout ' + name)), ms);
        v.addEventListener(name, () => { clearTimeout(t); ok(); }, {once: true});
        v.addEventListener('error', () => { clearTimeout(t); no(new Error(v.error?.message || 'decode error')); }, {once: true});
      });
      const loaded = once('loadeddata', 20000);
      v.src = URL.createObjectURL(new Blob([un64(file)], {type: mime}));
      await loaded;
      const tw = 640, th = Math.round(tw * v.videoHeight / v.videoWidth), cols = 3, pad = 12, bar = 30, head = 56;
      const rows = Math.ceil(marks.length / cols);
      const sheet = new OffscreenCanvas(cols * (tw + pad) + pad, head + rows * (th + bar + pad));
      const x = sheet.getContext('2d', {alpha: false});
      x.fillStyle = '#e2e8f0'; x.fillRect(0, 0, sheet.width, sheet.height);
      x.fillStyle = '#0f172a'; x.font = `600 24px ${FONT[C.lang]}`; x.textBaseline = 'middle'; x.fillText(title, pad, head / 2);
      x.imageSmoothingQuality = 'high';
      let worst = 0, worstAt = 0;
      for (let i = 0; i < marks.length; i++) {
        const seeked = once('seeked', 20000);
        v.currentTime = (marks[i] + .5) / C.fps;
        await seeked;
        const a = thumb(v), b = thumbs.get(marks[i]);
        let d = 0;
        for (let j = 0; j < a.length; j++) d += Math.abs(a[j] - b[j]);
        d /= a.length * .75;
        if (d > worst) { worst = d; worstAt = i; }
        const px = pad + (i % cols) * (tw + pad), py = head + Math.floor(i / cols) * (th + bar + pad);
        x.fillStyle = '#0f172a'; x.font = `500 18px ${FONT[C.lang]}`; x.fillText(labels[i], px, py + bar / 2);
        x.drawImage(v, px, py + bar, tw, th);
      }
      const jpg = new Uint8Array(await (await sheet.convertToBlob({type: 'image/jpeg', quality: .85})).arrayBuffer());
      const out = {width: v.videoWidth, height: v.videoHeight, duration: v.duration, worst, worstAt, sheet: b64(jpg)};
      URL.revokeObjectURL(v.src);
      return out;
    },
  };
})()
