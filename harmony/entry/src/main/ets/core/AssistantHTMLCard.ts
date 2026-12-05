import {
  deviceLookAccentText,
  deviceLookPalette,
  deviceLookSurface,
  normalizeHex
} from './DeviceLook.ts';
import type { DeviceLookPackageColors } from './DeviceLook.ts';

export type HTMLCardRequestKind = 'reply' | 'open';
export type HTMLCardDisplayMode = 'inline' | 'side_panel' | 'fullscreen';

export interface HTMLCardRequest {
  kind: HTMLCardRequestKind;
  text: string;
  url: string;
}

export interface HTMLCardResizeEvent {
  kind: 'resize';
  height: number;
}

export interface HTMLCardDisplayModeEvent {
  kind: 'display_mode';
  mode: HTMLCardDisplayMode;
}

/**
 * Full semantic `--p-*` CSS variable token contract mapped from HarmonyOS `Colors` and `NativeLookTheme`.
 */
export interface HTMLCardThemeTokens {
  readonly page: string;
  readonly canvas: string;
  readonly surface: string;
  readonly inset: string;
  readonly hover: string;
  readonly ink: string;
  readonly ink2: string;
  readonly ink3: string;
  readonly border: string;
  readonly borderStrong: string;
  readonly accent: string;
  readonly accentInk: string;
  readonly accentTint: string;
  readonly green: string;
  readonly greenTint: string;
  readonly orange: string;
  readonly orangeTint: string;
  readonly red: string;
  readonly redTint: string;
  readonly ai: string;
  readonly aiTint: string;
  readonly fontSans: string;
  readonly fontMono: string;
  readonly radiusCard: string;
  readonly radiusControl: string;
}

export interface HTMLCardThemeOverrides {
  readonly styleId?: string;
  readonly accentId?: string;
  readonly stylePage?: string;
  readonly styleCard?: string;
  readonly styleEdge?: string;
  readonly interfaceAccent?: string;
  readonly avatarColors?: DeviceLookPackageColors;
}

export interface HTMLCardDocumentOptions {
  readonly theme?: HTMLCardThemeTokens;
  readonly themeOverrides?: HTMLCardThemeOverrides;
  readonly displayMode?: HTMLCardDisplayMode;
  readonly displayModes?: HTMLCardDisplayMode[];
  readonly locale?: string;
  readonly containerWidth?: number;
  readonly mcpAppsReady?: boolean;
  readonly streaming?: boolean;
  readonly morphThrottleMs?: number;
}

/**
 * Independent client-side verification gate for HarmonyOS ArkWeb HTML sandbox execution.
 * MUST remain `false` until real API 26 physical multi-form-factor verification completes
 * per `docs/harmony/device-validation.md`.
 */
export const HTML_SANDBOX_VERIFIED: boolean = false;

export const HTML_CARD_MIN_HEIGHT: number = 160;
export const HTML_CARD_ADAPTIVE_MIN_HEIGHT: number = 44;
export const HTML_CARD_MAX_HEIGHT: number = 640;
export const HTML_CARD_DEFAULT_HEIGHT: number = 320;
export const HTML_CARD_CONTENT_MOST: number = 100_000;
export const HTML_CARD_MAX_REPLY: number = 2000;
export const HTML_CARD_MAX_URL: number = 4096;
export const HTML_CARD_MAX_BUDGET: number = 2;
export const HTML_BRIDGE_VERSION: string = '1.1';
export const HTML_BRIDGE_TIER: string = 'tier1';

const MAX_BRIDGE_PAYLOAD_LENGTH: number = 32768;
const DEFAULT_MORPH_THROTTLE_MS: number = 75;
const SAFE_CSS_VALUE_RE: RegExp = /^[#a-zA-Z0-9(),.%'"\s/_-]+$/;

export function clampHTMLCardHeight(height?: number): number {
  if (height === undefined || !Number.isFinite(height)) return HTML_CARD_DEFAULT_HEIGHT;
  const rounded = Math.round(height);
  if (rounded < HTML_CARD_MIN_HEIGHT) return HTML_CARD_MIN_HEIGHT;
  if (rounded > HTML_CARD_MAX_HEIGHT) return HTML_CARD_MAX_HEIGHT;
  return rounded;
}

/**
 * Clamps an adaptive `ResizeObserver` or SEP-1865 `ui/size-changed` content height:
 * rejects non-finite / non-positive heights, caps malicious measurements at `HTML_CARD_CONTENT_MOST` (100_000),
 * and clamps inline frame height to `[44..640]`.
 */
export function clampAdaptiveHTMLCardHeight(rawHeight?: number): number | undefined {
  if (rawHeight === undefined || !Number.isFinite(rawHeight) || rawHeight <= 0) return undefined;
  const bounded = rawHeight > HTML_CARD_CONTENT_MOST ? HTML_CARD_CONTENT_MOST : rawHeight;
  const rounded = Math.round(bounded);
  if (rounded < HTML_CARD_ADAPTIVE_MIN_HEIGHT) return HTML_CARD_ADAPTIVE_MIN_HEIGHT;
  if (rounded > HTML_CARD_MAX_HEIGHT) return HTML_CARD_MAX_HEIGHT;
  return rounded;
}

export function isValidHTMLCardDisplayMode(mode: string): boolean {
  return mode === 'inline' || mode === 'side_panel' || mode === 'fullscreen';
}

function sanitizeCssValue(value: string, fallback: string): string {
  const trimmed = (value || '').trim();
  if (!trimmed || trimmed.length > 160 || !SAFE_CSS_VALUE_RE.test(trimmed)) return fallback;
  return trimmed;
}

function hexAlphaTint(hex: string, alphaHex: string, fallback: string): string {
  const normalized = normalizeHex(hex);
  if (!normalized) return fallback;
  const r = Number.parseInt(normalized.slice(1, 3), 16);
  const g = Number.parseInt(normalized.slice(3, 5), 16);
  const b = Number.parseInt(normalized.slice(5, 7), 16);
  const a = Number.parseInt(alphaHex, 16) / 255;
  return 'rgba(' + String(r) + ',' + String(g) + ',' + String(b) + ',' + a.toFixed(2) + ')';
}

/**
 * Resolves all 25 `--p-*` semantic CSS variables from HarmonyOS `Colors` resources and `NativeLookTheme` palettes.
 */
export function resolveHTMLCardThemeTokens(dark: boolean, overrides?: HTMLCardThemeOverrides): HTMLCardThemeTokens {
  const styleId = (overrides?.styleId || 'glass').trim() || 'glass';
  const accentId = (overrides?.accentId || 'style').trim() || 'style';
  const palette = deviceLookPalette(accentId, styleId, overrides?.avatarColors);
  const lookColors = dark ? palette.dark : palette.light;
  const lookSurface = deviceLookSurface(styleId, accentId, dark, palette);

  const pageDefault = dark ? '#000000' : '#F2F2F7';
  const canvasDefault = dark ? '#101012' : '#FFFFFF';
  const surfaceDefault = dark ? '#1C1C1E' : '#FFFFFF';
  const insetDefault = dark ? '#2C2C2E' : '#E7E7ED';
  const hoverDefault = dark ? '#28282A' : '#EEEEEF';
  const inkDefault = dark ? '#F5F5F7' : '#19191D';
  const ink2Default = dark ? '#ACACB3' : '#62636C';
  const ink3Default = dark ? 'rgba(235,235,245,0.30)' : 'rgba(60,60,67,0.30)';
  const borderDefault = dark ? '#39393D' : '#E5E5EA';
  const borderStrongDefault = dark ? '#545458' : '#C7C7CC';

  const page = sanitizeCssValue(overrides?.stylePage || lookSurface.page || pageDefault, pageDefault);
  const canvas = sanitizeCssValue(overrides?.stylePage || lookSurface.page || canvasDefault, canvasDefault);
  const surface = sanitizeCssValue(overrides?.styleCard || lookSurface.card || surfaceDefault, surfaceDefault);
  const border = sanitizeCssValue(overrides?.styleEdge || lookSurface.edge || borderDefault, borderDefault);

  const accentCandidate = normalizeHex(overrides?.interfaceAccent || '') || lookColors.brand;
  const accent = sanitizeCssValue(accentCandidate, dark ? '#0A84FF' : '#007AFF');
  const accentInk = sanitizeCssValue(deviceLookAccentText(accent), '#FFFFFF');
  const accentTint = hexAlphaTint(accent, dark ? '29' : '1F', dark ? '#1F3551' : '#E5EEFC');

  const green = dark ? '#30D158' : '#1D7A4C';
  const greenTint = dark ? 'rgba(48,209,88,0.16)' : 'rgba(29,122,76,0.12)';
  const orange = dark ? '#FFB224' : '#9B5500';
  const orangeTint = dark ? 'rgba(255,178,36,0.16)' : 'rgba(155,85,0,0.12)';
  const red = dark ? '#FFB4AB' : '#BA1A1A';
  const redTint = dark ? 'rgba(255,99,105,0.16)' : 'rgba(186,26,26,0.12)';
  const ai = dark ? '#9C94FF' : '#5B4FD6';
  const aiTint = dark ? 'rgba(156,148,255,0.16)' : 'rgba(91,79,214,0.12)';

  return {
    page: page,
    canvas: canvas,
    surface: surface,
    inset: insetDefault,
    hover: hoverDefault,
    ink: inkDefault,
    ink2: ink2Default,
    ink3: ink3Default,
    border: border,
    borderStrong: borderStrongDefault,
    accent: accent,
    accentInk: accentInk,
    accentTint: accentTint,
    green: green,
    greenTint: greenTint,
    orange: orange,
    orangeTint: orangeTint,
    red: red,
    redTint: redTint,
    ai: ai,
    aiTint: aiTint,
    fontSans: 'HarmonyOS Sans,system-ui,-apple-system,sans-serif',
    fontMono: 'ui-monospace,SFMono-Regular,Menlo,monospace',
    radiusCard: '16px',
    radiusControl: '10px'
  };
}

export function themeTokensToRecord(tokens: HTMLCardThemeTokens): Record<string, string> {
  const vars: Record<string, string> = {};
  vars['--p-page'] = tokens.page;
  vars['--p-canvas'] = tokens.canvas;
  vars['--p-surface'] = tokens.surface;
  vars['--p-inset'] = tokens.inset;
  vars['--p-hover'] = tokens.hover;
  vars['--p-ink'] = tokens.ink;
  vars['--p-ink-2'] = tokens.ink2;
  vars['--p-ink-3'] = tokens.ink3;
  vars['--p-border'] = tokens.border;
  vars['--p-border-strong'] = tokens.borderStrong;
  vars['--p-accent'] = tokens.accent;
  vars['--p-accent-ink'] = tokens.accentInk;
  vars['--p-accent-tint'] = tokens.accentTint;
  vars['--p-green'] = tokens.green;
  vars['--p-green-tint'] = tokens.greenTint;
  vars['--p-orange'] = tokens.orange;
  vars['--p-orange-tint'] = tokens.orangeTint;
  vars['--p-red'] = tokens.red;
  vars['--p-red-tint'] = tokens.redTint;
  vars['--p-ai'] = tokens.ai;
  vars['--p-ai-tint'] = tokens.aiTint;
  vars['--p-font-sans'] = tokens.fontSans;
  vars['--p-font-mono'] = tokens.fontMono;
  vars['--p-radius-card'] = tokens.radiusCard;
  vars['--p-radius-control'] = tokens.radiusControl;
  return vars;
}

export function formatHTMLCardThemeCSS(dark: boolean, tokens: HTMLCardThemeTokens): string {
  const vars = themeTokensToRecord(tokens);
  const parts: string[] = ['color-scheme:' + (dark ? 'dark' : 'light')];
  for (const key of Object.keys(vars)) {
    parts.push(key + ':' + vars[key]);
  }
  return ':root{' + parts.join(';') + ';}';
}

export function isAllowedSandboxSubresourceUrl(rawUrl: string): boolean {
  if (!rawUrl) return false;
  const trimmed = rawUrl.trim();
  const lower = trimmed.toLowerCase();
  return lower === 'about:blank' || lower.startsWith('data:') || lower.startsWith('blob:');
}

export function isSandboxInitialLoadUrl(rawUrl: string): boolean {
  if (!rawUrl) return false;
  const lower = rawUrl.trim().toLowerCase();
  return lower === 'about:blank' || lower.startsWith('data:text/html');
}

const B64_ALPHABET: string = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';

/** Encode an HTML document as UTF-8 Base64 so ArkWeb `loadData` never truncates at `#` or `%` in inline CSS/HTML. */
export function encodeHtmlUtf8Base64(text: string): string {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) {
      bytes.push(code);
    } else if (code < 0x800) {
      bytes.push(0xc0 | (code >> 6), 0x80 | (code & 0x3f));
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const low = text.charCodeAt(i + 1);
      if (low >= 0xdc00 && low <= 0xdfff) {
        const cp = 0x10000 + ((code - 0xd800) << 10) + (low - 0xdc00);
        bytes.push(
          0xf0 | (cp >> 18),
          0x80 | ((cp >> 12) & 0x3f),
          0x80 | ((cp >> 6) & 0x3f),
          0x80 | (cp & 0x3f)
        );
        i++;
      } else {
        bytes.push(0xef, 0xbf, 0xbd);
      }
    } else {
      bytes.push(0xe0 | (code >> 12), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f));
    }
  }
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i];
    const hasB1 = i + 1 < bytes.length;
    const hasB2 = i + 2 < bytes.length;
    const b1 = hasB1 ? bytes[i + 1] : 0;
    const b2 = hasB2 ? bytes[i + 2] : 0;
    const triplet = (b0 << 16) | (b1 << 8) | b2;
    out += B64_ALPHABET.charAt((triplet >> 18) & 0x3f);
    out += B64_ALPHABET.charAt((triplet >> 12) & 0x3f);
    out += hasB1 ? B64_ALPHABET.charAt((triplet >> 6) & 0x3f) : '=';
    out += hasB2 ? B64_ALPHABET.charAt(triplet & 0x3f) : '=';
  }
  return out;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function hasControlCharsExceptWhitespace(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if ((code < 0x20 && code !== 0x09 && code !== 0x0a && code !== 0x0d) || code === 0x7f) {
      return true;
    }
  }
  return false;
}

function parseEnvelopeRecord(
  rawJson: string,
  expectedInstance: string,
  isMainFrame: boolean
): Record<string, Object> | undefined {
  if (!isMainFrame || !expectedInstance || !rawJson || rawJson.length > MAX_BRIDGE_PAYLOAD_LENGTH) {
    return undefined;
  }
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch (_) {
    return undefined;
  }
  const record = asRecord(parsed);
  if (!record) return undefined;
  const instanceValue = record['instance'];
  if (typeof instanceValue !== 'string' || instanceValue !== expectedInstance) {
    return undefined;
  }
  return record;
}

export function validateHTMLReplyText(rawText: string): string | undefined {
  const trimmed = rawText.trim();
  if (!trimmed) return undefined;
  if (Array.from(trimmed).length > HTML_CARD_MAX_REPLY) return undefined;
  if (hasControlCharsExceptWhitespace(trimmed)) return undefined;
  if (trimmed.toLowerCase().includes('persona-action')) return undefined;
  return trimmed;
}

export function parseHTMLCardBridgeMessage(
  rawJson: string,
  expectedInstance: string,
  isMainFrame: boolean,
  urlAllowed: (rawUrl: string) => boolean
): HTMLCardRequest | undefined {
  const record = parseEnvelopeRecord(rawJson, expectedInstance, isMainFrame);
  if (!record) return undefined;

  const kindValue = record['kind'];
  if (kindValue === 'reply') {
    const textValue = record['text'];
    if (typeof textValue !== 'string') return undefined;
    const trimmed = validateHTMLReplyText(textValue);
    if (!trimmed) return undefined;
    return { kind: 'reply', text: trimmed, url: '' };
  }

  if (kindValue === 'open') {
    const urlValue = record['url'];
    if (typeof urlValue !== 'string') return undefined;
    if (!urlValue || urlValue.length > HTML_CARD_MAX_URL) return undefined;
    if (!urlAllowed(urlValue)) return undefined;
    return { kind: 'open', text: '', url: urlValue };
  }

  return undefined;
}

export function parseHTMLCardResizeMessage(
  rawJson: string,
  expectedInstance: string,
  isMainFrame: boolean
): HTMLCardResizeEvent | undefined {
  const record = parseEnvelopeRecord(rawJson, expectedInstance, isMainFrame);
  if (!record || record['kind'] !== 'resize') return undefined;
  const heightValue = record['height'];
  if (typeof heightValue !== 'number') return undefined;
  const clamped = clampAdaptiveHTMLCardHeight(heightValue);
  if (clamped === undefined) return undefined;
  return { kind: 'resize', height: clamped };
}

export function parseHTMLCardDisplayModeMessage(
  rawJson: string,
  expectedInstance: string,
  isMainFrame: boolean
): HTMLCardDisplayModeEvent | undefined {
  const record = parseEnvelopeRecord(rawJson, expectedInstance, isMainFrame);
  if (!record || record['kind'] !== 'display_mode') return undefined;
  const modeValue = record['mode'];
  if (typeof modeValue !== 'string' || !isValidHTMLCardDisplayMode(modeValue)) return undefined;
  return { kind: 'display_mode', mode: modeValue as HTMLCardDisplayMode };
}

function safeJsonForInlineScript(value: Object): string {
  return JSON.stringify(value)
    .replace(/</g, '\\u003c')
    .replace(/>/g, '\\u003e')
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}

export function buildSandboxedHTMLDocument(
  html: string,
  instance: string,
  dark: boolean,
  options?: HTMLCardDocumentOptions
): string {
  const safeNonceJson = safeJsonForInlineScript(instance);
  const csp = [
    "default-src 'none'",
    "script-src 'unsafe-inline' 'unsafe-eval' data: blob:",
    "style-src 'unsafe-inline' data: blob:",
    "img-src data: blob:",
    "font-src data: blob:",
    "media-src data: blob:",
    "connect-src 'none'",
    "frame-src 'none'",
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'none'"
  ].join('; ');

  const tokens = options?.theme || resolveHTMLCardThemeTokens(dark, options?.themeOverrides);
  const rootCss = formatHTMLCardThemeCSS(dark, tokens);
  const displayModes: HTMLCardDisplayMode[] = options?.displayModes && options.displayModes.length > 0
    ? options.displayModes
    : ['inline', 'fullscreen'];
  const mcpAppsReady = options?.mcpAppsReady !== false;
  const throttleMs = typeof options?.morphThrottleMs === 'number' && Number.isFinite(options.morphThrottleMs)
    ? Math.max(50, Math.min(100, Math.round(options.morphThrottleMs)))
    : DEFAULT_MORPH_THROTTLE_MS;
  const hostCapJson = safeJsonForInlineScript({
    bridgeVersion: HTML_BRIDGE_VERSION,
    displayModes: displayModes,
    tier: HTML_BRIDGE_TIER,
    mcpAppsReady: mcpAppsReady
  });

  const bridgeScript = [
    '(function(){',
    'var host=window.__personaHost;',
    'try{delete window.__personaHost;}catch(_e){}',
    'if(typeof window.__personaHost!=="undefined"){try{window.__personaHost=undefined;}catch(_e2){}}',
    'var nonce=' + safeNonceJson + ';',
    'var CONTENT_MOST=' + String(HTML_CARD_CONTENT_MOST) + ';',
    'var MORPH_MS=' + String(throttleMs) + ';',
    'function send(payload){',
    'if(!host||typeof host.post!=="function"){return false;}',
    'try{host.post(JSON.stringify(payload));return true;}catch(_e3){return false;}',
    '}',
    'var hostInfo=Object.freeze(' + hostCapJson + ');',
    'var rpcListeners=[];',
    'function postRpc(msg){',
    'if(!msg||typeof msg!=="object"){return false;}',
    'return send({instance:nonce,kind:"rpc",payload:msg});',
    '}',
    'var api=Object.freeze({',
    'host:hostInfo,',
    'reply:function(text){return send({instance:nonce,kind:"reply",text:typeof text==="string"?text:String(text==null?"":text)});},',
    'open:function(url){return send({instance:nonce,kind:"open",url:typeof url==="string"?url:String(url==null?"":url)});},',
    'resize:function(h){var n=Number(h);if(!isFinite(n)||n<=0){return false;}return send({instance:nonce,kind:"resize",height:Math.min(n,CONTENT_MOST)});},',
    'requestDisplayMode:function(mode){return send({instance:nonce,kind:"display_mode",mode:String(mode||"inline")});},',
    'postRpc:postRpc,',
    'onRpc:function(fn){if(typeof fn==="function"){rpcListeners.push(fn);}}',
    '});',
    'try{Object.defineProperty(window,"persona",{value:api,writable:false,configurable:false,enumerable:true});}',
    'catch(_e4){window.persona=api;}',
    'window.__personaDeliverRpc=function(raw){',
    'var parsed=null;try{parsed=typeof raw==="string"?JSON.parse(raw):raw;}catch(_e5){return;}',
    'for(var i=0;i<rpcListeners.length;i++){try{rpcListeners[i](parsed);}catch(_e6){}}',
    'try{window.dispatchEvent(new MessageEvent("message",{data:parsed}));}catch(_e7){}',
    '};',
    'window.__personaApplyTheme=function(vars,scheme){',
    'var root=document.documentElement;if(!root)return;',
    'if(scheme==="dark"||scheme==="light"){root.style.colorScheme=scheme;}',
    'if(vars&&typeof vars==="object"){var ks=Object.keys(vars);for(var i=0;i<ks.length;i++){if(ks[i].indexOf("--p-")===0){root.style.setProperty(ks[i],String(vars[ks[i]]));}}}',
    '};',
    'function morphNode(from,to){',
    'if(!from||!to)return;',
    'if(from.nodeType!==to.nodeType||from.nodeName!==to.nodeName){from.parentNode&&from.parentNode.replaceChild(to.cloneNode(true),from);return;}',
    'if(from.nodeType===3){if(from.nodeValue!==to.nodeValue){from.nodeValue=to.nodeValue;}return;}',
    'if(from.nodeType!==1)return;',
    'if(from.nodeName==="SCRIPT")return;',
    'var toAttrs=to.attributes,fromAttrs=from.attributes;',
    'for(var a=0;a<toAttrs.length;a++){var at=toAttrs[a];if(from.getAttribute(at.name)!==at.value){from.setAttribute(at.name,at.value);}}',
    'for(var b=fromAttrs.length-1;b>=0;b--){var af=fromAttrs[b];if(!to.hasAttribute(af.name)){from.removeAttribute(af.name);}}',
    'var fc=from.childNodes,tc=to.childNodes;',
    'for(var i=0;i<tc.length;i++){if(i>=fc.length){from.appendChild(tc[i].cloneNode(true));}else{morphNode(fc[i],tc[i]);}}',
    'while(from.childNodes.length>tc.length){from.removeChild(from.lastChild);}',
    '}',
    'var morphTimer=0,pendingHtml=null,pendingFinal=false;',
    'function flushMorph(){',
    'morphTimer=0;if(pendingHtml===null||!document.body)return;',
    'var nextHtml=pendingHtml,isFinal=pendingFinal;pendingHtml=null;',
    'var tpl=document.createElement("template");tpl.innerHTML=nextHtml;',
    'var scripts=[];var sList=tpl.content.querySelectorAll("script");',
    'for(var i=0;i<sList.length;i++){scripts.push(sList[i].textContent||"");sList[i].parentNode&&sList[i].parentNode.removeChild(sList[i]);}',
    'var container=document.createElement("body");container.appendChild(tpl.content.cloneNode(true));',
    'morphNode(document.body,container);',
    'if(isFinal&&scripts.length){for(var j=0;j<scripts.length;j++){if(scripts[j]){var sc=document.createElement("script");sc.textContent=scripts[j];document.body.appendChild(sc);}}}',
    'scheduleResize();',
    '}',
    'window.__personaApplyMorph=function(htmlChunk,finalized){',
    'pendingHtml=String(htmlChunk||"");pendingFinal=!!finalized;',
    'if(finalized){if(morphTimer){clearTimeout(morphTimer);morphTimer=0;}flushMorph();return;}',
    'if(!morphTimer){morphTimer=setTimeout(flushMorph,MORPH_MS);}',
    '};',
    'var lastHeight=0,resizeTimer=0,rafPending=false;',
    'function emitResize(){',
    'rafPending=false;resizeTimer=0;',
    'var body=document.body,docEl=document.documentElement;if(!body||!docEl)return;',
    'var h=Math.max(body.scrollHeight||0,body.offsetHeight||0,docEl.scrollHeight||0);',
    'if(!isFinite(h)||h<=0)return;',
    'if(h>CONTENT_MOST){h=CONTENT_MOST;}',
    'var rounded=Math.round(h);',
    'if(rounded===lastHeight)return;',
    'lastHeight=rounded;',
    'send({instance:nonce,kind:"resize",height:rounded});',
    '}',
    'function scheduleResize(){',
    'if(resizeTimer)return;',
    'resizeTimer=setTimeout(function(){resizeTimer=0;if(!rafPending){rafPending=true;if(typeof requestAnimationFrame==="function"){requestAnimationFrame(emitResize);}else{emitResize();}}},60);',
    '}',
    'function attachObserver(){',
    'if(typeof ResizeObserver==="function"&&document.body){var ro=new ResizeObserver(scheduleResize);ro.observe(document.body);if(document.documentElement){ro.observe(document.documentElement);}}',
    'scheduleResize();',
    '}',
    'if(document.readyState==="loading"){document.addEventListener("DOMContentLoaded",attachObserver);}else{attachObserver();}',
    '})();'
  ].join('');

  return [
    '<!doctype html>',
    '<html><head><meta charset="utf-8">',
    '<meta name="viewport" content="width=device-width,initial-scale=1">',
    '<meta http-equiv="Content-Security-Policy" content="' + csp + '">',
    '<style>' + rootCss + 'html,body{margin:0;padding:8px;box-sizing:border-box;width:100%;overflow-x:hidden;background:var(--p-surface);color:var(--p-ink);font-family:var(--p-font-sans);}</style>',
    '<script>' + bridgeScript + '</script>',
    '</head><body>',
    html,
    '</body></html>'
  ].join('');
}

export function sameHTMLCardRequest(a: HTMLCardRequest | undefined, b: HTMLCardRequest | undefined): boolean {
  if (!a || !b) return false;
  return a.kind === b.kind && a.text === b.text && a.url === b.url;
}

/** Coordinates confirmation mutex, single-reply lock, and decline muting for an HTML card. */
export class HTMLCardActionState {
  pending: HTMLCardRequest | undefined = undefined;
  sending: boolean = false;
  consumed: boolean = false;
  muted: boolean = false;

  receive(request: HTMLCardRequest, answered: boolean): boolean {
    if (this.muted || this.sending || this.pending !== undefined) return false;
    if (request.kind === 'reply' && (answered || this.consumed)) return false;
    this.pending = request;
    return true;
  }

  approve(request: HTMLCardRequest, answered: boolean): boolean {
    if (!sameHTMLCardRequest(this.pending, request) || this.sending) return false;
    if (request.kind === 'reply' && (answered || this.consumed)) {
      this.pending = undefined;
      return false;
    }
    this.pending = undefined;
    this.sending = true;
    return true;
  }

  complete(request: HTMLCardRequest, success: boolean): void {
    this.sending = false;
    if (request.kind === 'reply' && success) {
      this.consumed = true;
    }
  }

  decline(): void {
    if (this.pending === undefined) return;
    this.pending = undefined;
    this.muted = true;
  }

  dismiss(): void {
    this.pending = undefined;
  }

  restart(): void {
    this.pending = undefined;
    this.muted = false;
  }
}

/** Bounds concurrently active sandboxed HTML WebViews across the app. */
export class HTMLExecutionBudget {
  static readonly shared: HTMLExecutionBudget = new HTMLExecutionBudget(HTML_CARD_MAX_BUDGET);
  static readonly maximum: number = HTML_CARD_MAX_BUDGET;

  readonly maxConcurrent: number;
  private owners: Set<string> = new Set();
  private listeners: Set<() => void> = new Set();

  constructor(maxConcurrent: number = HTML_CARD_MAX_BUDGET) {
    this.maxConcurrent = maxConcurrent > 0 ? maxConcurrent : HTML_CARD_MAX_BUDGET;
  }

  count(): number {
    return this.owners.size;
  }

  has(owner: string): boolean {
    return this.owners.has(owner);
  }

  ownersList(): string[] {
    return Array.from(this.owners);
  }

  acquire(owner: string): boolean {
    if (!owner) return false;
    if (this.owners.has(owner)) return true;
    if (this.owners.size >= this.maxConcurrent) return false;
    this.owners.add(owner);
    this.notify();
    return true;
  }

  release(owner: string): boolean {
    if (!this.owners.delete(owner)) return false;
    this.notify();
    return true;
  }

  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return (): void => {
      this.listeners.delete(listener);
    };
  }

  private notify(): void {
    const snapshot = Array.from(this.listeners);
    for (let i = 0; i < snapshot.length; i++) {
      snapshot[i]();
    }
  }
}
