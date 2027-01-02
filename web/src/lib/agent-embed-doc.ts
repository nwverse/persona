// Builds the sandboxed `srcdoc` HTML document for Antigravity `<agent-embed>` widgets:
// - Strict `default-src 'none'` CSP (allowing only inline styles/scripts, data:/blob: images/fonts, and the local Tailwind asset when used)
// - Rewrites the exact gstatic Tailwind script reference to the locally hosted static asset
// - Maps Persona `--p-*` theme tokens to Antigravity semantic CSS variables, base typography, live theme updates (`themechange`), and ResizeObserver height reporting

import { BASE } from "./base";
import pageDefaults from "../styles.css?page-tokens";
import { CHART_TOKENS, P_TOKEN_MAP, sanitizeThemeValue, type PTokenName, type ThemeSnapshot } from "./html-runtime/theme-tokens";

export const GSTATIC_TAILWIND_URL = "https://www.gstatic.com/antigravity/web/dev/tailwindcss.min.js";
export const LOCAL_TAILWIND_PATH = "/agent-embed/tailwindcss.min.js";

export const AGENT_EMBED_NARROW_BREAKPOINT_PX = 640;
export const AGENT_EMBED_MAX_HEIGHT_NARROW = 12_000;
export const AGENT_EMBED_MAX_HEIGHT_WIDE = 20_000;
export const AGENT_EMBED_MIN_HEIGHT = 48;

export const AGENT_EMBED_OSCILLATION_WINDOW_MS = 1_500;
export const AGENT_EMBED_OSCILLATION_COOLDOWN_MS = 3_000;
export const AGENT_EMBED_OSCILLATION_THRESHOLD = 4;
export const AGENT_EMBED_RUNAWAY_GROWTH_THRESHOLD = 8;
export const AGENT_EMBED_LIGHTBOX_MAX_IMAGES = 100;
export const AGENT_EMBED_LIGHTBOX_MAX_SRC_BYTES = 16 * 1024 * 1024;

export const ANTIGRAVITY_THEME_VAR_NAMES = [
  "--background",
  "--content",
  "--card",
  "--sidebar",
  "--card-border",
  "--border",
  "--foreground",
  "--muted-foreground",
  "--placeholder",
  "--code-foreground",
  "--primary",
  "--primary-foreground",
  "--secondary",
  "--secondary-foreground",
  "--accent",
  "--link",
  "--success",
  "--warning",
  "--error",
  "--chart-1",
  "--chart-2",
  "--chart-3",
  "--chart-4",
  "--chart-5",
  "--chart-6",
] as const;

const SAFE_SCRIPT_URL_RE = /^https?:\/\/[^\s"'<>`;]+$/i;
const GSTATIC_SCRIPT_TAG_RE = /<script\b([^>]*?)\bsrc\s*=\s*(["'])https:\/\/www\.gstatic\.com\/antigravity\/web\/dev\/tailwindcss\.min\.js\2([^>]*)>/gi;

/** Resolves the absolute URL for the locally hosted Tailwind runtime, respecting reverse-proxy `BASE`. */
export function localTailwindURL(
  origin = typeof window !== "undefined" ? window.location.origin : "",
  base = BASE,
): string {
  const prefix = base ? base.replace(/\/+$/, "") : "";
  const path = `${prefix}${LOCAL_TAILWIND_PATH}`;
  return origin && origin !== "null" ? `${origin.replace(/\/+$/, "")}${path}` : path;
}

/**
 * Maps Persona's live `--p-*` theme snapshot onto Antigravity's semantic CSS variables
 * (plus the underlying `--p-*` variables for compatibility). A base value the snapshot lacks is the token's default in
 * styles.css (light or dark), never a color of its own; the charts take the page's chart colors (CHART_TOKENS).
 */
export function mapPersonaToAntigravityThemeVars(snap: ThemeSnapshot): Record<string, string> {
  const dark = snap.dark;
  const defaults = dark ? pageDefaults.dark : pageDefaults.light;
  const pick = (key: PTokenName): string => sanitizeThemeValue(snap.vars[key] ?? "") || defaults[P_TOKEN_MAP[key].slice(2)] || "";

  const background = pick("--p-page");
  const card = pick("--p-surface");
  const sidebar = pick("--p-canvas");
  const cardBorder = pick("--p-border");
  const border = pick("--p-border-strong");
  const foreground = pick("--p-ink");
  const mutedForeground = pick("--p-ink-2");
  const placeholder = pick("--p-ink-3");
  const primary = pick("--p-accent");
  const primaryForeground = pick("--p-accent-ink");
  const secondary = pick("--p-inset");
  const accent = pick("--p-accent-tint");
  const success = pick("--p-green");
  const warning = pick("--p-orange");
  const error = pick("--p-red");

  const mapped: Record<string, string> = {
    "--background": background,
    "--content": background,
    "--card": card,
    "--sidebar": sidebar,
    "--card-border": cardBorder,
    "--border": border,
    "--foreground": foreground,
    "--muted-foreground": mutedForeground,
    "--placeholder": placeholder,
    "--code-foreground": foreground,
    "--primary": primary,
    "--primary-foreground": primaryForeground,
    "--secondary": secondary,
    "--secondary-foreground": foreground,
    "--accent": accent,
    "--link": primary,
    "--success": success,
    "--warning": warning,
    "--error": error,
  };
  CHART_TOKENS.forEach((token, i) => {
    const value = sanitizeThemeValue(snap.chart?.[token] ?? "");
    if (value) mapped[`--chart-${i + 1}`] = value;
  });

  for (const [k, raw] of Object.entries(snap.vars)) {
    if (!/^--p-[a-z0-9-]+$/.test(k)) continue;
    const clean = sanitizeThemeValue(String(raw ?? ""));
    if (clean) mapped[k] = clean;
  }

  return mapped;
}

/** Rewrites exact `<script src="https://www.gstatic.com/antigravity/web/dev/tailwindcss.min.js">` tags to the local URL. */
export function rewriteTailwindScriptTag(
  html: string,
  localUrl: string,
): { html: string; replaced: boolean } {
  let replaced = false;
  const safeUrl = SAFE_SCRIPT_URL_RE.test(localUrl) ? localUrl : "";
  if (!safeUrl) return { html, replaced: false };
  const next = html.replace(GSTATIC_SCRIPT_TAG_RE, (_match, before: string, quote: string, after: string) => {
    replaced = true;
    return `<script${before}src=${quote}${safeUrl}${quote}${after}>`;
  });
  return { html: next, replaced };
}

/** Builds the strict `default-src 'none'` CSP for `<agent-embed>` srcdoc frames. */
export function buildAgentEmbedCsp(allowedTailwindUrl?: string): string {
  const safeTailwind = allowedTailwindUrl && SAFE_SCRIPT_URL_RE.test(allowedTailwindUrl) ? allowedTailwindUrl : "";
  const scriptSrc = safeTailwind ? `script-src 'unsafe-inline' ${safeTailwind}` : "script-src 'unsafe-inline'";
  return [
    "default-src 'none'",
    scriptSrc,
    "style-src 'unsafe-inline'",
    "img-src data: blob:",
    "font-src data: blob:",
    "media-src 'none'",
    "connect-src 'none'",
    "frame-src 'none'",
    "child-src 'none'",
    "worker-src 'none'",
    "object-src 'none'",
    "manifest-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
  ].join("; ");
}

function escapeInlineJson(value: unknown): string {
  return JSON.stringify(value)
    .replace(/</g, "\\u003c")
    .replace(/>/g, "\\u003e")
    .replace(/&/g, "\\u0026")
    .replace(/\u2028/g, "\\u2028")
    .replace(/\u2029/g, "\\u2029");
}

function escapeAttr(value: string): string {
  return value.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function buildThemeStyleBlock(dark: boolean, vars: Readonly<Record<string, string>>): string {
  const decls = [`color-scheme:${dark ? "dark" : "light"}`];
  for (const [k, v] of Object.entries(vars)) {
    if (!/^--[a-z0-9-]+$/.test(k)) continue;
    const clean = sanitizeThemeValue(v);
    if (clean) decls.push(`${k}:${clean}`);
  }
  return [
    `:root{${decls.join(";")}}`,
    `html,body{margin:0;padding:0;background:transparent;color:var(--foreground);font-family:var(--p-font-sans,ui-sans-serif,system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif);}`,
    `body{font-size:0.875rem;}`,
  ].join("\n");
}

function buildShimScript(nonce: string, dark: boolean): string {
  const cfg = escapeInlineJson({ nonce, dark });
  return `(function(){
"use strict";
var CFG=${cfg};
var D=document;
var R=D.documentElement;
function syncSchemeClass(isDark){
  R.style.colorScheme=isDark?"dark":"light";
  R.classList.toggle("dark",isDark);
  R.classList.toggle("light",!isDark);
}
syncSchemeClass(!!CFG.dark);
function applyTheme(isDark,vars){
  if(typeof isDark==="boolean")syncSchemeClass(isDark);
  if(vars&&typeof vars==="object"){
    var keys=Object.keys(vars);
    for(var i=0;i<keys.length;i++){
      var k=keys[i];
      if(/^--[a-z0-9-]+$/.test(k)){
        var v=String(vars[k]);
        if(v.length<=256&&!/[;{}<>\\\\]|url\\s*\\(|@import|expression\\s*\\(|javascript:/i.test(v)){
          R.style.setProperty(k,v);
        }
      }
    }
  }
  try{window.dispatchEvent(new Event("themechange"));}catch(e){}
}
window.addEventListener("message",function(e){
  var m=e.data;
  if(!m||m.__personaAgentEmbed!==true||m.nonce!==CFG.nonce)return;
  if(m.kind==="theme")applyTheme(m.dark,m.vars);
});
D.addEventListener("click",function(e){
  if(e.defaultPrevented)return;
  var t=e.target;
  if(!t||typeof t.closest!=="function")return;
  var label=t.closest("label");
  if(!label)return;
  var nested=t.closest("a,button,input,select,textarea");
  if(nested&&nested!==label)return;
  var ctrl=label.control;
  if(!ctrl){
    var forId=label.getAttribute("for");
    if(forId)ctrl=D.getElementById(forId);
  }
  if(ctrl&&!ctrl.disabled&&typeof ctrl.focus==="function"){
    try{ctrl.focus(e.detail>0?{preventScroll:true,focusVisible:false}:{preventScroll:true});}catch(err){
      try{ctrl.focus({preventScroll:true});}catch(err2){}
    }
  }
},true);
function safeImgSrc(raw){
  if(typeof raw!=="string"||/[\\x00-\\x1f\\x7f]/.test(raw))return "";
  var s=raw.trim();
  if(!s)return "";
  if(/^data:image\\/(?:png|jpeg|jpg|gif|webp|avif|bmp|x-icon|vnd\\.microsoft\\.icon)(?:;[a-z0-9.+-]+=[a-z0-9._+-]+)*(?:;base64)?,/i.test(s)){
    return s;
  }
  if(/^blob:/i.test(s))return s;
  return "";
}
function imgSrcForLightbox(im){
  var raw=im.currentSrc||im.getAttribute("src")||"";
  var src=safeImgSrc(raw);
  if(!src)return "";
  if(/^blob:/i.test(src)&&im.complete&&im.naturalWidth>0&&im.naturalHeight>0&&im.naturalWidth*im.naturalHeight<=16000000){
    try{
      var cv=D.createElement("canvas");
      cv.width=im.naturalWidth;
      cv.height=im.naturalHeight;
      var ctx=cv.getContext("2d");
      if(ctx){
        ctx.drawImage(im,0,0);
        var dataUrl=cv.toDataURL("image/png");
        if(safeImgSrc(dataUrl))return dataUrl;
      }
    }catch(err){}
  }
  return src;
}
function postOpenImage(src,name,images,index){
  if(!window.parent||window.parent===window)return;
  window.parent.postMessage({
    __personaAgentEmbed:true,
    nonce:CFG.nonce,
    kind:"open-image",
    src:src,
    name:name,
    images:images,
    index:index
  },"*");
}
D.addEventListener("click",function(e){
  if(e.defaultPrevented||e.button!==0||e.metaKey||e.ctrlKey||e.shiftKey||e.altKey)return;
  var t=e.target;
  if(!t||t.nodeType!==1||t.tagName!=="IMG")return;
  if(typeof t.closest==="function"&&t.closest("a,button,label,summary,[role=button],[role=link],[data-no-lightbox]"))return;
  var src=imgSrcForLightbox(t);
  if(!src)return;
  var imgs=D.querySelectorAll("img");
  var list=[];
  var idx=0;
  var matched=false;
  for(var i=0;i<imgs.length&&list.length<100;i++){
    var im=imgs[i];
    if(typeof im.closest==="function"&&im.closest("a,button,label,summary,[role=button],[role=link],[data-no-lightbox]"))continue;
    var imSrc=im===t?src:imgSrcForLightbox(im);
    if(!imSrc)continue;
    var imName=String(im.getAttribute("alt")||im.getAttribute("title")||"").trim().slice(0,200);
    if(im===t){idx=list.length;matched=true;}
    list.push({src:imSrc,name:imName});
  }
  if(!matched){
    idx=0;
    list=[{src:src,name:String(t.getAttribute("alt")||t.getAttribute("title")||"").trim().slice(0,200)}];
  }
  postOpenImage(src,list[idx].name,list,idx);
},false);
var lastH=-1;
var rafId=0;
function measure(){
  rafId=0;
  var b=D.body;
  if(!b)return;
  var rect=b.getBoundingClientRect();
  var h=Math.ceil(Math.max(b.scrollHeight||0,rect?rect.height:0));
  if(h>0&&h!==lastH){
    lastH=h;
    if(window.parent&&window.parent!==window){
      window.parent.postMessage({__personaAgentEmbed:true,nonce:CFG.nonce,kind:"resize",height:h},"*");
    }
  }
}
function schedule(){
  if(rafId)return;
  if(typeof requestAnimationFrame==="function")rafId=requestAnimationFrame(measure);
  else measure();
}
function watch(){
  schedule();
  if(typeof ResizeObserver==="function"){
    var ro=new ResizeObserver(schedule);
    if(D.body)ro.observe(D.body);
    ro.observe(R);
  }
  if(typeof MutationObserver==="function"&&D.body){
    var mo=new MutationObserver(schedule);
    mo.observe(D.body,{childList:true,subtree:true,attributes:true});
  }
}
if(D.readyState==="loading")D.addEventListener("DOMContentLoaded",watch,{once:true});
else watch();
window.addEventListener("load",schedule,{once:true});
})();`;
}

export interface AgentEmbedDocumentOptions {
  html: string;
  nonce: string;
  theme: ThemeSnapshot;
  localTailwindUrl?: string;
}

function isAsciiWhitespace(ch: string): boolean {
  return ch === " " || ch === "\t" || ch === "\n" || ch === "\r" || ch === "\f";
}

function skipLeadingTrivia(html: string, start: number): number {
  let pos = start;
  while (pos < html.length) {
    while (pos < html.length && isAsciiWhitespace(html[pos])) pos++;
    if (!html.startsWith("<!--", pos)) break;
    // HTML5 abrupt-closing comments (<!--> and <!--->) and standard/bang endings (--> and --!>).
    if (html.startsWith("<!-->", pos)) {
      pos += 5;
      continue;
    }
    if (html.startsWith("<!--->", pos)) {
      pos += 6;
      continue;
    }
    const endStandard = html.indexOf("-->", pos + 4);
    const endBang = html.indexOf("--!>", pos + 4);
    if (endStandard === -1 && endBang === -1) break;
    if (endStandard !== -1 && (endBang === -1 || endStandard < endBang)) {
      pos = endStandard + 3;
    } else {
      pos = endBang + 4;
    }
  }
  return pos;
}

function matchDoctype(html: string, pos: number): number {
  if (html.slice(pos, pos + 9).toLowerCase() !== "<!doctype") return -1;
  const after = html[pos + 9];
  if (after !== undefined && !isAsciiWhitespace(after) && after !== ">") return -1;
  const close = html.indexOf(">", pos + 9);
  if (close === -1) return -1;
  const nestedOpen = html.indexOf("<", pos + 9);
  if (nestedOpen !== -1 && nestedOpen < close) return -1;
  return close + 1;
}

function matchOpeningTag(html: string, pos: number, tagName: string): number {
  const prefix = `<${tagName}`;
  if (html.slice(pos, pos + prefix.length).toLowerCase() !== prefix) return -1;
  let i = pos + prefix.length;
  if (i >= html.length || (!isAsciiWhitespace(html[i]) && html[i] !== ">")) return -1;
  while (i < html.length) {
    while (i < html.length && isAsciiWhitespace(html[i])) i++;
    if (i >= html.length) return -1;
    if (html[i] === ">") return i + 1;
    if (html[i] === "/" || html[i] === "<" || html[i] === "=" || html[i] === '"' || html[i] === "'") return -1;
    while (
      i < html.length &&
      !isAsciiWhitespace(html[i]) &&
      html[i] !== "=" &&
      html[i] !== ">" &&
      html[i] !== "/" &&
      html[i] !== "<"
    ) {
      i++;
    }
    while (i < html.length && isAsciiWhitespace(html[i])) i++;
    if (html[i] !== "=") continue;
    i++;
    while (i < html.length && isAsciiWhitespace(html[i])) i++;
    if (i >= html.length) return -1;
    const ch = html[i];
    if (ch === '"' || ch === "'") {
      const end = html.indexOf(ch, i + 1);
      if (end === -1) return -1;
      i = end + 1;
    } else {
      if (ch === ">" || ch === "<") return -1;
      while (i < html.length && !isAsciiWhitespace(html[i]) && html[i] !== ">") {
        if (html[i] === '"' || html[i] === "'" || html[i] === "<" || html[i] === "`") return -1;
        i++;
      }
    }
  }
  return -1;
}

function findPrologHeadInsertion(html: string): { mode: "in-head" | "after-html"; index: number } | null {
  let pos = skipLeadingTrivia(html, 0);
  const doctypeEnd = matchDoctype(html, pos);
  if (doctypeEnd !== -1) {
    pos = skipLeadingTrivia(html, doctypeEnd);
  }
  const htmlEnd = matchOpeningTag(html, pos, "html");
  if (htmlEnd !== -1) {
    const afterHtml = skipLeadingTrivia(html, htmlEnd);
    const headEnd = matchOpeningTag(html, afterHtml, "head");
    if (headEnd !== -1) return { mode: "in-head", index: headEnd };
    return { mode: "after-html", index: htmlEnd };
  }
  const headEnd = matchOpeningTag(html, pos, "head");
  if (headEnd !== -1) return { mode: "in-head", index: headEnd };
  return null;
}

/**
 * Produces the final sandboxed `srcdoc` HTML with strict CSP, local Tailwind rewrite,
 * Antigravity semantic theme CSS variables, base typography, live `themechange` sync,
 * and ResizeObserver height reporting injected at the very top of `<head>`.
 */
export function buildAgentEmbedDocument({
  html,
  nonce,
  theme,
  localTailwindUrl = localTailwindURL(),
}: AgentEmbedDocumentOptions): { srcDoc: string; tailwindReplaced: boolean; csp: string } {
  const withoutBom = html.replace(/^\uFEFF+/, "");
  const { html: rewrittenHtml, replaced } = rewriteTailwindScriptTag(withoutBom, localTailwindUrl);
  const csp = buildAgentEmbedCsp(replaced ? localTailwindUrl : undefined);
  const themeVars = mapPersonaToAntigravityThemeVars(theme);
  const headInjection = [
    `<meta http-equiv="Content-Security-Policy" content="${escapeAttr(csp)}">`,
    `<style data-persona-agent-embed-theme>${buildThemeStyleBlock(theme.dark, themeVars)}</style>`,
    `<script data-persona-agent-embed-shim>${buildShimScript(nonce, theme.dark)}</script>`,
  ].join("\n");

  const insertion = findPrologHeadInsertion(rewrittenHtml);
  if (insertion?.mode === "in-head") {
    const srcDoc = `${rewrittenHtml.slice(0, insertion.index)}\n${headInjection}\n${rewrittenHtml.slice(insertion.index)}`;
    return { srcDoc, tailwindReplaced: replaced, csp };
  }

  if (insertion?.mode === "after-html") {
    const srcDoc = `${rewrittenHtml.slice(0, insertion.index)}\n<head>\n${headInjection}\n</head>\n${rewrittenHtml.slice(insertion.index)}`;
    return { srcDoc, tailwindReplaced: replaced, csp };
  }

  const srcDoc = `<!DOCTYPE html>\n<html>\n<head>\n${headInjection}\n</head>\n<body>\n${rewrittenHtml}\n</body>\n</html>`;
  return { srcDoc, tailwindReplaced: replaced, csp };
}

/** Clamps reported embed height to the responsive viewport cap (<= 12,000px narrow, <= 20,000px wide). */
export function clampAgentEmbedHeight(measuredHeight: number, narrowViewport: boolean): number {
  const max = narrowViewport ? AGENT_EMBED_MAX_HEIGHT_NARROW : AGENT_EMBED_MAX_HEIGHT_WIDE;
  if (!Number.isFinite(measuredHeight) || measuredHeight <= 0) return AGENT_EMBED_MIN_HEIGHT;
  return Math.max(AGENT_EMBED_MIN_HEIGHT, Math.min(Math.ceil(measuredHeight), max));
}

export interface AgentEmbedLightboxImage {
  src: string;
  name?: string;
}

export interface AgentEmbedLightboxRequest {
  images: AgentEmbedLightboxImage[];
  index: number;
}

const SAFE_LIGHTBOX_DATA_IMAGE_RE = /^data:image\/(?:png|jpeg|jpg|gif|webp|avif|bmp|x-icon|vnd\.microsoft\.icon)(?:;[a-z0-9.+-]+=[a-z0-9._+-]+)*(?:;base64)?,/i;
const SAFE_OPAQUE_BLOB_RE = /^blob:null\/[^\s"'<>`]+$/i;
const LIGHTBOX_CTRL_RE = /[\x00-\x1f\x7f]/;

/**
 * Validates an image URL sent from an opaque-origin `<agent-embed>` iframe for opening in Persona's
 * host ImageViewer. Only non-scriptable raster `data:image/*` (excluding SVG/HTML) and opaque-origin
 * or same-origin `blob:` URLs within size limits are permitted; `http(s):`, cross-origin `blob:`,
 * `javascript:`, `file:`, `data:text/html`, and `data:image/svg+xml` are rejected.
 */
export function sanitizeAgentEmbedImageSrc(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  if (LIGHTBOX_CTRL_RE.test(raw)) return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > AGENT_EMBED_LIGHTBOX_MAX_SRC_BYTES) {
    return null;
  }
  if (SAFE_LIGHTBOX_DATA_IMAGE_RE.test(trimmed)) return trimmed;
  if (SAFE_OPAQUE_BLOB_RE.test(trimmed)) return trimmed;
  if (
    typeof location !== "undefined" &&
    location.origin &&
    location.origin !== "null" &&
    trimmed.startsWith(`blob:${location.origin}/`) &&
    !/[\s"'<>`]/.test(trimmed)
  ) {
    return trimmed;
  }
  return null;
}

function sanitizeImageLabel(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const clean = raw.replace(/[\x00-\x1f\x7f]/g, " ").trim().slice(0, 200);
  return clean || undefined;
}

/**
 * Parses an image-lightbox request sent by an `<agent-embed>` iframe:
 * - Shim / native protocol: `{ __personaAgentEmbed: true, nonce, kind: "open-image", src?, name?, images?, index? }`
 * - Compatible notification protocol: `{ method: "t3/notifications/open-image" | "persona/notifications/open-image", nonce, params: { src?, name?, images?, index? } }`
 *
 * Both protocols require an exact non-empty `nonce` match (preventing arbitrary scripts inside the
 * `allow-scripts` iframe from invoking host-chrome ImageViewer spoofing) and strict URL sanitization.
 */
export function parseAgentEmbedLightboxMessage(
  data: unknown,
  expectedNonce: string,
): AgentEmbedLightboxRequest | null {
  if (!data || typeof data !== "object") return null;
  if (typeof expectedNonce !== "string" || !expectedNonce) return null;
  const msg = data as Record<string, unknown>;
  if (msg.nonce !== expectedNonce) return null;
  let payload: Record<string, unknown> | null = null;
  if (msg.__personaAgentEmbed === true) {
    if (msg.kind !== "open-image") return null;
    payload = msg;
  } else if (
    (msg.method === "t3/notifications/open-image" || msg.method === "persona/notifications/open-image") &&
    msg.params &&
    typeof msg.params === "object"
  ) {
    payload = msg.params as Record<string, unknown>;
  } else {
    return null;
  }

  const images: AgentEmbedLightboxImage[] = [];
  let requestedIndex =
    typeof payload.index === "number" && Number.isFinite(payload.index) ? Math.floor(payload.index) : 0;
  let mappedIndex = -1;

  if (Array.isArray(payload.images)) {
    const rawList = payload.images;
    for (let i = 0; i < rawList.length && images.length < AGENT_EMBED_LIGHTBOX_MAX_IMAGES; i++) {
      const entry = rawList[i];
      if (!entry || typeof entry !== "object") continue;
      const rec = entry as Record<string, unknown>;
      const src = sanitizeAgentEmbedImageSrc(rec.src);
      if (!src) continue;
      if (i === requestedIndex) mappedIndex = images.length;
      const name = sanitizeImageLabel(rec.name ?? rec.alt ?? rec.label);
      images.push(name ? { src, name } : { src });
    }
  }

  const fallbackSrc = sanitizeAgentEmbedImageSrc(payload.src);
  if (images.length === 0) {
    if (!fallbackSrc) return null;
    const name = sanitizeImageLabel(payload.name ?? payload.alt ?? payload.label);
    return { images: [name ? { src: fallbackSrc, name } : { src: fallbackSrc }], index: 0 };
  }

  if (mappedIndex < 0) {
    if (fallbackSrc) {
      const found = images.findIndex((it) => it.src === fallbackSrc);
      mappedIndex = found >= 0 ? found : 0;
    } else {
      mappedIndex = Math.min(Math.max(requestedIndex, 0), images.length - 1);
    }
  }

  return { images, index: mappedIndex };
}

export interface AgentEmbedResizeState {
  settled: boolean;
  renderedHeight: number;
  pendingShrink: number | null;
  /** Direction of the previous settled height change (`+1` grew, `-1` shrank, `0` none). */
  lastResizeDir?: -1 | 0 | 1;
  /** Count of consecutive alternating direction flips within the oscillation window. */
  oscillationFlips?: number;
  /** Count of consecutive non-decreasing accelerating growth steps within the oscillation window (catches `110vh` runaway feedback). */
  runawayGrowthSteps?: number;
  /** Previous positive height delta in the current accelerating-growth run. */
  lastGrowthDelta?: number;
  /** Initial positive height delta of the current accelerating-growth run (requires super-linear growth `delta > runawayFirstDelta`). */
  runawayFirstDelta?: number;
  /** Timestamp (ms) of the start of the current oscillation/runaway detection window. */
  oscillationWindowStartMs?: number;
  /** Timestamp (ms) of the last observed resize report (used to release a lock only after a full quiet cooldown). */
  lastResizeEventMs?: number;
  /** Peak clamped height observed during the current oscillation burst. */
  oscillationPeakHeight?: number;
  /** When set, height is locked to this peak value to stop `vh`/feedback oscillation loops until a quiet cooldown elapses. */
  oscillationLockedHeight?: number | null;
}

export interface AgentEmbedResizeInput {
  rawHeight: number;
  narrowViewport: boolean;
  visible: boolean;
  scrollable: boolean;
  belowSpace: number;
  /** Monotonic timestamp in ms for host-side oscillation detection. */
  nowMs?: number;
}

export interface AgentEmbedResizeTransition {
  state: AgentEmbedResizeState;
  changed: boolean;
  dispatchAnchor: boolean;
  captureAnchor: boolean;
  /** True when the resize state machine has locked height after detecting rapid grow/shrink oscillation. */
  oscillationLocked?: boolean;
}

/**
 * Pure state-transition kernel for AgentEmbed height updates (initial settle, oscillation lock,
 * off-screen bypass, deferred bottom-edge shrink, and visible scroll-anchor emission).
 */
export function stepAgentEmbedResize(
  prev: AgentEmbedResizeState,
  input: AgentEmbedResizeInput,
): AgentEmbedResizeTransition {
  const rawClamped = Math.max(AGENT_EMBED_MIN_HEIGHT, clampAgentEmbedHeight(input.rawHeight, input.narrowViewport));
  const nowMs = typeof input.nowMs === "number" && Number.isFinite(input.nowMs) ? input.nowMs : null;

  if (!prev.settled) {
    return {
      state: {
        settled: true,
        renderedHeight: rawClamped,
        pendingShrink: null,
        lastResizeDir: 0,
        oscillationFlips: 0,
        runawayGrowthSteps: 0,
        lastGrowthDelta: 0,
        runawayFirstDelta: 0,
        oscillationWindowStartMs: 0,
        lastResizeEventMs: nowMs ?? 0,
        oscillationPeakHeight: rawClamped,
        oscillationLockedHeight: null,
      },
      changed: true,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: false,
    };
  }

  // Once oscillation-locked (e.g. a `100vh`/`110vh` feedback loop), ignore further churn while
  // updates keep arriving, and release the lock only after a full quiet cooldown with no resize
  // reports so legitimate later user interactions or deferred layout changes can still resize.
  let effectivePrev = prev;
  if (prev.oscillationLockedHeight != null) {
    const quietElapsed =
      nowMs !== null &&
      typeof prev.lastResizeEventMs === "number" &&
      prev.lastResizeEventMs > 0 &&
      nowMs >= prev.lastResizeEventMs &&
      nowMs - prev.lastResizeEventMs >= AGENT_EMBED_OSCILLATION_COOLDOWN_MS;
    if (quietElapsed) {
      effectivePrev = {
        ...prev,
        lastResizeDir: 0,
        oscillationFlips: 0,
        runawayGrowthSteps: 0,
        lastGrowthDelta: 0,
        runawayFirstDelta: 0,
        oscillationWindowStartMs: 0,
        oscillationPeakHeight: prev.renderedHeight,
        oscillationLockedHeight: null,
      };
    } else {
      const lockedCap = clampAgentEmbedHeight(prev.oscillationLockedHeight, input.narrowViewport);
      const currH = prev.renderedHeight;
      const nextLastEventMs =
        nowMs !== null && rawClamped !== lockedCap ? nowMs : (prev.lastResizeEventMs ?? 0);
      if (lockedCap === currH) {
        return {
          state: {
            ...prev,
            pendingShrink: null,
            lastResizeEventMs: nextLastEventMs,
            oscillationLockedHeight: lockedCap,
          },
          changed: false,
          dispatchAnchor: false,
          captureAnchor: false,
          oscillationLocked: true,
        };
      }
      if (!input.visible) {
        return {
          state: {
            ...prev,
            renderedHeight: lockedCap,
            pendingShrink: null,
            lastResizeEventMs: nextLastEventMs,
            oscillationLockedHeight: lockedCap,
          },
          changed: true,
          dispatchAnchor: false,
          captureAnchor: false,
          oscillationLocked: true,
        };
      }
      let appliedH = lockedCap;
      let pendingShrink: number | null = null;
      if (lockedCap < currH && input.scrollable) {
        const maxShrink = Math.floor(Math.max(0, input.belowSpace));
        if (currH - lockedCap > maxShrink) {
          appliedH = Math.max(lockedCap, currH - maxShrink);
          pendingShrink = lockedCap;
        }
      }
      if (appliedH === currH) {
        return {
          state: {
            ...prev,
            pendingShrink,
            lastResizeEventMs: nextLastEventMs,
            oscillationLockedHeight: lockedCap,
          },
          changed: false,
          dispatchAnchor: false,
          captureAnchor: false,
          oscillationLocked: true,
        };
      }
      return {
        state: {
          ...prev,
          renderedHeight: appliedH,
          pendingShrink,
          lastResizeEventMs: nextLastEventMs,
          oscillationLockedHeight: lockedCap,
        },
        changed: true,
        dispatchAnchor: true,
        captureAnchor: true,
        oscillationLocked: true,
      };
    }
  }

  const currH = effectivePrev.renderedHeight;
  let targetH = rawClamped;
  let lastResizeDir: -1 | 0 | 1 = effectivePrev.lastResizeDir ?? 0;
  let oscillationFlips = effectivePrev.oscillationFlips ?? 0;
  let runawayGrowthSteps = effectivePrev.runawayGrowthSteps ?? 0;
  let lastGrowthDelta = effectivePrev.lastGrowthDelta ?? 0;
  let runawayFirstDelta = effectivePrev.runawayFirstDelta ?? 0;
  let oscillationWindowStartMs = effectivePrev.oscillationWindowStartMs ?? 0;
  let lastResizeEventMs = effectivePrev.lastResizeEventMs ?? 0;
  let oscillationPeakHeight = Math.max(effectivePrev.oscillationPeakHeight ?? currH, currH);
  let oscillationLockedHeight: number | null = null;

  if (targetH !== currH) {
    const dir: -1 | 1 = targetH > currH ? 1 : -1;
    const delta = Math.abs(targetH - currH);
    if (nowMs !== null) {
      lastResizeEventMs = nowMs;
      const withinWindow =
        oscillationWindowStartMs > 0 &&
        nowMs >= oscillationWindowStartMs &&
        nowMs - oscillationWindowStartMs <= AGENT_EMBED_OSCILLATION_WINDOW_MS;
      if (!withinWindow) {
        oscillationFlips = 0;
        runawayGrowthSteps = dir === 1 ? 1 : 0;
        lastGrowthDelta = dir === 1 ? delta : 0;
        runawayFirstDelta = dir === 1 ? delta : 0;
        oscillationWindowStartMs = nowMs;
        oscillationPeakHeight = Math.max(currH, targetH);
      } else if (lastResizeDir !== 0 && dir !== lastResizeDir) {
        oscillationFlips += 1;
        runawayGrowthSteps = dir === 1 ? 1 : 0;
        lastGrowthDelta = dir === 1 ? delta : 0;
        runawayFirstDelta = dir === 1 ? delta : 0;
        oscillationPeakHeight = Math.max(oscillationPeakHeight, currH, targetH);
        if (oscillationFlips >= AGENT_EMBED_OSCILLATION_THRESHOLD) {
          oscillationLockedHeight = clampAgentEmbedHeight(oscillationPeakHeight, input.narrowViewport);
          targetH = oscillationLockedHeight;
        }
      } else {
        oscillationPeakHeight = Math.max(oscillationPeakHeight, currH, targetH);
        if (dir === 1) {
          if (lastGrowthDelta <= 0) {
            runawayGrowthSteps = 1;
            lastGrowthDelta = delta;
            runawayFirstDelta = delta;
          } else if (delta >= lastGrowthDelta) {
            runawayGrowthSteps += 1;
            lastGrowthDelta = delta;
            if (
              runawayGrowthSteps >= AGENT_EMBED_RUNAWAY_GROWTH_THRESHOLD &&
              delta > runawayFirstDelta
            ) {
              oscillationLockedHeight = clampAgentEmbedHeight(oscillationPeakHeight, input.narrowViewport);
              targetH = oscillationLockedHeight;
            }
          } else {
            // Ordinary progressive or decelerating growth (e.g. images decoding across frames)
            // resets the accelerating-runaway counter instead of tripping the lock.
            runawayGrowthSteps = 1;
            lastGrowthDelta = delta;
            runawayFirstDelta = delta;
          }
        } else {
          runawayGrowthSteps = 0;
          lastGrowthDelta = 0;
          runawayFirstDelta = 0;
        }
      }
    }
    lastResizeDir = dir;
  }

  const oscState = {
    lastResizeDir,
    oscillationFlips,
    runawayGrowthSteps,
    lastGrowthDelta,
    runawayFirstDelta,
    oscillationWindowStartMs,
    lastResizeEventMs,
    oscillationPeakHeight,
    oscillationLockedHeight,
  };

  if (targetH === currH) {
    return {
      state: { settled: true, renderedHeight: currH, pendingShrink: null, ...oscState },
      changed: false,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: oscillationLockedHeight !== null,
    };
  }
  if (!input.visible) {
    return {
      state: { settled: true, renderedHeight: targetH, pendingShrink: null, ...oscState },
      changed: true,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: oscillationLockedHeight !== null,
    };
  }
  let appliedH = targetH;
  let pendingShrink: number | null = null;
  if (targetH < currH && input.scrollable) {
    const maxShrink = Math.floor(Math.max(0, input.belowSpace));
    if (currH - targetH > maxShrink) {
      appliedH = Math.max(targetH, currH - maxShrink);
      pendingShrink = targetH;
    }
  }
  if (appliedH === currH) {
    return {
      state: { settled: true, renderedHeight: currH, pendingShrink, ...oscState },
      changed: false,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: oscillationLockedHeight !== null,
    };
  }
  return {
    state: { settled: true, renderedHeight: appliedH, pendingShrink, ...oscState },
    changed: true,
    dispatchAnchor: true,
    captureAnchor: true,
    oscillationLocked: oscillationLockedHeight !== null,
  };
}

/**
 * Pure transition for releasing a deferred bottom-edge shrink when the user scrolls away from the end
 * or when the scroll container becomes non-scrollable (`!scrollable`).
 */
export function releaseAgentEmbedPendingShrink(
  prev: AgentEmbedResizeState,
  input: { visible: boolean; belowSpace: number; scrollable?: boolean },
): AgentEmbedResizeTransition {
  const targetH = prev.pendingShrink;
  if (targetH === null) {
    return {
      state: prev,
      changed: false,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: prev.oscillationLockedHeight != null,
    };
  }
  const currH = prev.renderedHeight;
  if (targetH >= currH) {
    return {
      state: { ...prev, pendingShrink: null },
      changed: false,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: prev.oscillationLockedHeight != null,
    };
  }
  if (input.scrollable === false) {
    return {
      state: { ...prev, settled: prev.settled, renderedHeight: targetH, pendingShrink: null },
      changed: true,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: prev.oscillationLockedHeight != null,
    };
  }
  const maxShrink = Math.floor(Math.max(0, input.belowSpace));
  if (maxShrink <= 0) {
    return {
      state: prev,
      changed: false,
      dispatchAnchor: false,
      captureAnchor: false,
      oscillationLocked: prev.oscillationLockedHeight != null,
    };
  }
  const appliedH = Math.max(targetH, currH - maxShrink);
  const nextPending = appliedH === targetH ? null : targetH;
  return {
    state: { ...prev, settled: prev.settled, renderedHeight: appliedH, pendingShrink: nextPending },
    changed: appliedH !== currH,
    // Scroll-driven shrink release must not emit `persona:html-card-resize`, so it never
    // cancels an active message-navigation glide or landing in ChatView (mirrors HtmlCard).
    dispatchAnchor: false,
    captureAnchor: appliedH !== currH && input.visible,
    oscillationLocked: prev.oscillationLockedHeight != null,
  };
}
