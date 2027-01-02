// Called by the app (`MarkdownRenderer`): draws into #out and returns its size in points (a formula in a line of text
// also where its line is, `line`) or a source error.
// Rejected calls are environment or rendering failures, so the app can retry them.
let count = 0;

// The box of everything drawn: KaTeX moves its pieces with relative offsets (a fraction's numerator, a sum's limits)
// outside its own box, so its box alone cut the formula off. What a box clips does not count, the box does: a root's line
// and a brace are paths 400 em long cut to the formula's width, and every formula with one came out 2048 pt wide.
// [x, y, width, height] in the page.
function size(el) {
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  const clipped = new Set();
  for (const e of [el, ...el.querySelectorAll("*")]) { // a parent comes before its children
    if (e !== el && (clipped.has(e.parentElement) || getComputedStyle(e.parentElement).overflowX !== "visible")) {
      clipped.add(e);
      continue;
    }
    const r = e.getBoundingClientRect();
    if (r.width === 0 || r.height === 0) continue;
    x0 = Math.min(x0, r.left); y0 = Math.min(y0, r.top);
    x1 = Math.max(x1, r.right); y1 = Math.max(y1, r.bottom);
  }
  if (!isFinite(x0)) return [0, 0, 0, 0];
  const sx = window.scrollX, sy = window.scrollY;
  return [Math.floor(x0 + sx), Math.floor(y0 + sy), Math.ceil(x1 - x0) + 1, Math.ceil(y1 - y0) + 1];
}

// A formula in a line of text: where its baseline is, and the top and bottom of its TeX box (KaTeX's struts: its
// height above the baseline and depth below), in the page. The box `size` measures is the page's line box around the
// formula, much taller than the formula, so the app crops to this and sets the formula on the line's baseline.
function line(el) {
  const mark = document.createElement("span");
  mark.style.cssText = "display:inline-block;width:0;height:0;vertical-align:baseline";
  el.appendChild(mark); // an empty inline-block's bottom is its baseline
  const sy = window.scrollY, baseline = mark.getBoundingClientRect().bottom + sy;
  mark.remove();
  let top = baseline, bottom = baseline;
  for (const strut of el.querySelectorAll(".strut")) {
    const r = strut.getBoundingClientRect();
    top = Math.min(top, r.top + sy);
    bottom = Math.max(bottom, r.bottom + sy);
  }
  return [baseline, top, bottom];
}

// Two frames, so what was just drawn is laid out and painted; or a short wait where no frames come (the Mac's
// offscreen window is never on screen, and waiting on requestAnimationFrame there hung every drawing).
function frame() {
  return new Promise((done) => {
    const late = setTimeout(done, 80);
    requestAnimationFrame(() => requestAnimationFrame(() => { clearTimeout(late); done(); }));
  });
}

// After the app's snapshot: nothing left on the page.
window.clearOut = () => { document.getElementById("out").innerHTML = ""; };

// KaTeX's fonts, loaded once before the first formula: fonts.ready alone resolved before they had started loading
// (nothing laid out with them yet), and the snapshot had blank glyphs.
const katexFonts = ["Main", "Math", "AMS", "Size1", "Size2", "Size3", "Size4", "Caligraphic", "Fraktur", "SansSerif", "Script", "Typewriter"];
let fontsLoaded = null;
function loadFonts() {
  if (!fontsLoaded) {
    fontsLoaded = Promise.all(katexFonts.flatMap((f) => ["", "italic ", "bold "].map((s) => document.fonts.load(s + "16px KaTeX_" + f).catch(() => null))));
  }
  return fontsLoaded;
}

window.renderMath = async (tex, display, points) => {
  await loadFonts();
  const out = document.getElementById("out");
  out.className = display ? "block" : "inline";
  out.style.fontSize = points + "px";
  out.style.color = "#000";
  try {
    katex.render(tex, out, { displayMode: display, throwOnError: true, output: "html", strict: "ignore", trust: false });
  } catch (error) {
    const parseError = window.katex?.ParseError;
    if (parseError && error instanceof parseError) return { sourceError: error.message };
    throw error;
  }
  out.getBoundingClientRect(); // lay it out, so any font it still needs starts loading
  await document.fonts.ready;
  await frame();
  return display ? size(out) : [...size(out), ...line(out)];
};

// Several formulas for lines of text in one pass: each in a row of its own set as #out is for one (`renderMath`), the
// rows under each other whole pixels apart, so every formula's pixels are what it has drawn alone. The answer has one
// entry per source, in order: its box and line as `renderMath` gives them, or its source error.
window.renderMathRows = async (sources, points) => {
  await loadFonts();
  const out = document.getElementById("out");
  out.className = "inline";
  out.style.fontSize = points + "px";
  out.style.color = "#000";
  out.innerHTML = "";
  const rows = sources.map((tex) => {
    const row = document.createElement("div");
    row.className = "row";
    out.appendChild(row);
    try {
      katex.render(tex, row, { displayMode: false, throwOnError: true, output: "html", strict: "ignore", trust: false });
    } catch (error) {
      const parseError = window.katex?.ParseError;
      if (!(parseError && error instanceof parseError)) throw error;
      row.remove();
      return { sourceError: error.message };
    }
    return row;
  });
  out.getBoundingClientRect(); // lay it out, so any font it still needs starts loading
  await document.fonts.ready;
  const boxes = rows.map((row) => row.sourceError ? null : [...size(row), ...line(row)]);
  let next = null; // where the next row's box starts
  const answers = rows.map((row, i) => {
    if (row.sourceError) return { sourceError: row.sourceError };
    const [x, y, width, height, baseline, top, bottom] = boxes[i];
    if (!width || !height) return [0, 0, 0, 0]; // nothing to see, as `size` says it
    const down = next === null ? 0 : next - y; // whole pixels: `size` rounds y and height
    row.style.top = down + "px";
    next = y + down + height + 16;
    return [x, y + down, width, height, baseline + down, top + down, bottom + down];
  });
  await frame();
  return answers;
};

// Mermaid (5.5 MB) is loaded on the first diagram, so a page that draws only formulas never parses it. A failed load
// leaves the next request free to load the script again.
let mermaidLoaded = null;
function loadMermaid() {
  if (!mermaidLoaded) {
    mermaidLoaded = new Promise((done, reject) => {
      const script = document.createElement("script");
      script.src = "mermaid.min.js";
      const failed = () => {
        mermaidLoaded = null;
        script.remove();
        reject(new Error("Mermaid script failed to load"));
      };
      script.onerror = failed;
      script.onload = () => {
        if (typeof window.mermaid?.render === "function") done();
        else failed();
      };
      document.head.appendChild(script);
    });
  }
  return mermaidLoaded;
}

window.renderMermaid = async (source, dark, points) => {
  await loadMermaid();
  const out = document.getElementById("out");
  out.className = "block";
  out.style.fontSize = points + "px";
  mermaid.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    suppressErrorRendering: true,
    theme: dark ? "dark" : "default",
    fontSize: points,
    htmlLabels: false,
    flowchart: { htmlLabels: false },
  });
  count += 1;
  let diagram;
  try {
    diagram = await mermaid.render("diagram" + count, source);
  } catch (error) {
    // Mermaid parses during render. Its diagram detection, Jison, and Langium errors have distinct signatures.
    const message = error instanceof Error ? error.message : String(error);
    if (error?.name === "UnknownDiagramError" || /^(?:Parse error on line|Lexical error on line|Parsing failed:)/.test(message)) {
      return { sourceError: message };
    }
    throw error;
  }
  out.innerHTML = diagram.svg;
  const el = out.querySelector("svg");
  // Mermaid sizes the SVG to its container (max-width: 100%); draw it at its own size.
  const box = el.viewBox && el.viewBox.baseVal;
  if (box && box.width > 0) {
    el.style.maxWidth = "none";
    el.setAttribute("width", Math.ceil(box.width));
    el.setAttribute("height", Math.ceil(box.height));
  }
  await frame();
  return size(out);
};
