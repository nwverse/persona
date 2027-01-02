// What the Feishu chat page (views/inbox/LarkThread.tsx) does besides reading and sending, after the phone's chat
// (iOS LarkChatView and friends): card buttons (LarkCardButton), @ in a group (LarkMentions), read receipts of my
// messages (LarkReadReceipts), reactions (LarkReactionsMoments), profile cards (LarkPeople), drafts per chat
// (LarkDrafts), and the chat's pictures for the viewer. The pure parts are tested without a DOM; the hub calls are thin.
import { api, ApiError, credentialOwner, enc, getToken, onCredentialChange } from "./api";
import { BASE } from "./base";
import { storedCredentials } from "./compatibility";
import { credentialEpoch, unsharedCredentialEpoch } from "./credential-epoch";
import { fingerprint } from "./feed-cache";
import { safeWebURL } from "./format";
import { safeApiPath } from "./safe-media-url";
import { comparePosition, mergeMessages, type LarkMessage, type LarkPage, type LarkPart } from "./inbox";
import { larkPath } from "./lark-accounts";
import { knownDefaultManager, onDefaultManager, withManager } from "./manager-choice";
import type { LarkPerson } from "./lark-people";

// ── card buttons ─────────────────────────────────────────

/** A button of a Feishu card: a link opens, a callback (`actionMethod` 2) is pressed as the user. */
export interface CardButton {
  /** What it says; "" for a button that only shows an icon. */
  label: string;
  /** Its tooltip when it has one (an icon-only button's accessible name). */
  tooltip?: string;
  /** The icon it leads with (`standard_icon` / `custom_icon` / `ud_icon`): a UD token, else a picture. */
  icon?: { token?: string; image?: string };
  /** The card's button style (`primary`, `danger`, `text`…; "default" when none). */
  kind: string;
  url?: string;
  action?: string;
  /** Turned off by the card, or neither a link nor a callback: drawn, not pressable (iOS LarkCardButton). */
  disabled: boolean;
}

function nodeText(n: Record<string, unknown>): string {
  const kids = Array.isArray(n.children) ? (n.children as Record<string, unknown>[]) : [];
  const own = typeof n.text === "string" ? n.text : n.text && typeof n.text === "object" && typeof (n.text as { content?: unknown }).content === "string" ? (n.text as { content: string }).content : "";
  if (own && !kids.length) return own;
  const inner = kids.map((k) => (k && typeof k === "object" ? nodeText(k) : "")).join("");
  return inner || own;
}

const ICON_TAGS = new Set(["standard_icon", "custom_icon", "ud_icon"]);

function safeIconImage(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  return safeApiPath(raw) ?? safeWebURL(raw, true);
}

function iconOf(n: Record<string, unknown>): CardButton["icon"] {
  const kids = Array.isArray(n.children) ? (n.children as unknown[]) : [];
  const k = kids.find((c): c is Record<string, unknown> => Boolean(c) && typeof c === "object" && ICON_TAGS.has(String((c as { tag?: unknown }).tag)));
  if (!k) return undefined;
  const token = typeof k.token === "string" && k.token ? k.token : undefined;
  const img = k.image && typeof k.image === "object" ? (k.image as { url?: unknown }).url : undefined;
  const image = safeIconImage(img);
  return { token, image };
}

function safeCardLink(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  if (!trimmed || /\s/.test(trimmed)) return undefined;
  return safeWebURL(trimmed);
}

/** The card's buttons in order (the `overflow` menu's options too), as iOS draws them: an icon-only one is kept, one
 * that does nothing is kept turned off; one with neither words nor an icon is left out. */
export function cardButtons(meta: Record<string, unknown> | undefined): CardButton[] {
  const out: CardButton[] = [];
  const add = (o: Record<string, unknown>, label: string, style?: unknown) => {
    const url = safeCardLink(o.url);
    const action = typeof o.actionId === "string" && o.actionMethod === 2 ? o.actionId : undefined;
    const tooltip = typeof o.tooltip === "string" && o.tooltip.trim() ? o.tooltip.trim() : undefined;
    const icon = iconOf(o);
    const text = label.trim();
    if (!text && !icon && !tooltip) return;
    const kind = style && typeof style === "object" && typeof (style as { type?: unknown }).type === "string" ? (style as { type: string }).type : "default";
    out.push({ label: text, kind, url, action, disabled: o.disabled === true || (!url && !action), ...(tooltip ? { tooltip } : {}), ...(icon ? { icon } : {}) });
  };
  const walk = (node: unknown) => {
    if (Array.isArray(node)) return node.forEach(walk);
    if (!node || typeof node !== "object") return;
    const o = node as Record<string, unknown>;
    if (o.tag === "button") return add(o, nodeText(o), o.style);
    if (o.tag === "overflow") {
      for (const opt of Array.isArray(o.options) ? o.options : []) if (opt && typeof opt === "object") add(opt as Record<string, unknown>, nodeText(opt as Record<string, unknown>));
      return;
    }
    for (const [k, v] of Object.entries(o)) if (k !== "header" && v && typeof v === "object") walk(v);
  };
  if (meta) walk(meta.body ?? meta.elements);
  return out;
}

/** A UD icon token drawn with the closest of the page's icons (iOS LarkCardIcon.symbol); undefined when none fits. */
export function cardIconName(token: string | undefined): string | undefined {
  const t = token?.toLowerCase();
  if (!t) return undefined;
  for (const [k, name] of CARD_ICONS) if (t.includes(k)) return name;
  return undefined;
}

const CARD_ICONS: [string, string][] = [
  ["warning", "warning"], ["alert", "warning"], ["error", "x"], ["close", "x"], ["cancel", "x"],
  ["info", "info"], ["succeed", "check"], ["success", "check"], ["done", "check"], ["check", "check"], ["yes", "check"],
  ["time", "clock"], ["clock", "clock"], ["calendar", "calendar"], ["member", "person"], ["group", "person"], ["people", "person"],
  ["user", "person"], ["contacts", "person"], ["link", "link"], ["external", "external"], ["doc", "read"], ["file", "read"],
  ["folder", "folder"], ["bell", "bell"], ["notice", "bell"], ["star", "star"], ["like", "heart"], ["chat", "chat"],
  ["message", "chat"], ["mail", "mail"], ["search", "search"], ["setting", "gear"], ["edit", "pencil"], ["delete", "trash"],
  ["add", "plus"], ["refresh", "retry"], ["down", "chevron"], ["robot", "sparkles"], ["ai", "sparkles"], ["lock", "lock"],
  ["chart", "chart"], ["data", "chart"], ["image", "image"], ["tag", "tag"], ["pin", "pin"], ["more", "more"],
];

/** Presses a card's callback button as the user (`POST /lark/messages/{id}/card-actions/{action}`). */
export function pressCardAction(messageID: string, action: string, ol?: number, manager?: string): Promise<unknown> {
  return api(larkPath(`/lark/messages/${enc(messageID)}/card-actions/${enc(action)}`, ol, manager), { method: "POST", json: {}, token: getToken() });
}

/** A page read around one message (`around=`, after a card button) merged into the loaded window. It overlaps the
 * window, so nothing between goes missing; where it reaches past an end, that end's cursor is the new page's. */
export function mergeAround(cur: LarkPage, got: LarkPage): LarkPage {
  const before = cur.messages;
  const add = mergeMessages([], got.messages ?? []);
  const out: LarkPage = { ...cur, messages: mergeMessages(before, add) };
  if (!add.length) return out;
  const first = before[0]?.position;
  const last = before[before.length - 1]?.position;
  if (first === undefined || comparePosition(add[0].position, first) < 0) {
    out.has_older = got.has_older;
    out.older_cursor = got.older_cursor;
  }
  if (last === undefined || comparePosition(add[add.length - 1].position, last) > 0) {
    out.has_newer = got.has_newer;
    out.newer_cursor = got.newer_cursor;
  }
  return out;
}

// ── media ────────────────────────────────────────────────

/** The chat's pictures in order (the viewer goes through them all), as `src` after `resolve`. */
export function chatImages(messages: LarkMessage[], resolve: (url?: string) => string | undefined): { id: string; src: string }[] {
  const out: { id: string; src: string }[] = [];
  for (const m of messages) {
    if (m.recalled) continue;
    (m.parts ?? []).forEach((p, i) => {
      if (p.kind !== "image") return;
      const src = resolve(p.url);
      if (src) out.push({ id: `${m.id}#${i}`, src });
    });
  }
  return out;
}

/** 240 KB, 1.2 MB (LarkFormat.fileSize); "" when unknown. */
export function fileSize(v: unknown): string {
  const n = typeof v === "number" ? v : typeof v === "string" ? Number(v) : NaN;
  if (!Number.isFinite(n) || n <= 0) return "";
  if (n < 1024) return `${n} B`;
  // The unit follows the number as it is shown: 1023.5 KB and up would read "1024 KB", 1023.95 MB and up "1024.0 MB".
  if (n < 1023.5 * 1024) return `${Math.round(n / 1024)} KB`;
  if (n < 1023.95 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(1)} GB`;
}

/** 0:09, 1:05 (LarkFormat.duration); "" when unknown. */
export function duration(ms: unknown): string {
  const n = typeof ms === "number" ? ms : typeof ms === "string" ? Number(ms) : NaN;
  if (!Number.isFinite(n) || n <= 0) return "";
  const s = Math.max(1, Math.round(n / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** A voice message (a `media` part with an audio type), not a video. */
export const isVoice = (p: LarkPart) => p.kind === "media" && String(p.metadata?.mime ?? "").startsWith("audio/");

// ── @ in a group ─────────────────────────────────────────

/** A chat's members for the @ picker (`GET …/members?q=`): the group nickname first, else the name. */
export async function chatMembers(feed: string, query: string, ol: number | undefined, signal?: AbortSignal, manager?: string): Promise<LarkPerson[]> {
  const r = await api<{ members?: LarkPerson[] }>(larkPath(`/lark/conversations/${enc(feed)}/members?q=${enc(query)}&limit=30`, ol, manager), { signal, token: getToken() });
  return (r.members ?? []).filter((m) => m.user_id && m.name);
}

/** "Everyone" (`user_id` "all"), offered first in a group when nothing or a part of its name is typed. */
export function withEveryone(people: LarkPerson[], query: string, everyone: string): LarkPerson[] {
  const q = query.trim().toLowerCase();
  if (q && !everyone.toLowerCase().includes(q) && !"all".startsWith(q)) return people;
  return [{ user_id: "all", name: everyone }, ...people.filter((p) => p.user_id !== "all")];
}

// ── read receipts ────────────────────────────────────────

export interface ReadState {
  message_id: string;
  read_count: number;
  unread_count: number;
}

/** What sits beside my message: "Read" / "Unread" in a one-to-one chat; in a group a ring filling as people read, a tick once
 * all have. Nothing without a receipt or with nobody to read it. */
export type ReadMark = { kind: "read" } | { kind: "unread" } | { kind: "all" } | { kind: "progress"; read: number; total: number };

export function readMark(s: ReadState | undefined, group: boolean): ReadMark | null {
  if (!s || s.read_count < 0 || s.unread_count < 0 || s.read_count + s.unread_count <= 0) return null;
  if (!group) return { kind: s.unread_count === 0 ? "read" : "unread" };
  if (s.unread_count === 0) return { kind: "all" };
  return { kind: "progress", read: s.read_count, total: s.read_count + s.unread_count };
}

/** Which of my messages to ask about (LarkReadReceipts): mine on screen, in Feishu already, not recalled; up to 100 in
 * one request, one request every 3 s at most; one everyone read is not asked again; an old hub (404) not at all. */
export class ReadReceipts {
  static readonly batch = 100;
  static readonly gap = 3000;
  states = new Map<string, ReadState>();
  private onScreen = new Set<string>();
  private due = new Set<string>();
  private lastAsked = -Infinity;
  unsupported = false;

  static tracks(m: LarkMessage): boolean {
    return Boolean(m.is_mine) && !m.recalled && !m.sending && !m.failed && m.type !== "SYSTEM" && Boolean(m.id) && !m.id.startsWith("temp-");
  }

  private final(id: string) {
    const s = this.states.get(id);
    return Boolean(s && s.unread_count === 0 && s.read_count > 0);
  }

  appeared(m: LarkMessage) {
    if (!ReadReceipts.tracks(m)) return;
    this.onScreen.add(m.id);
    if (!this.final(m.id)) this.due.add(m.id);
  }

  disappeared(id: string) {
    this.onScreen.delete(id);
    this.due.delete(id);
  }

  /** Something changed in the chat: mine on screen that not everyone read are asked about again. */
  changed() {
    for (const id of this.onScreen) if (!this.final(id)) this.due.add(id);
  }

  /** Ms until the next request may go (0: now); null when there is nothing to ask. */
  wait(now: number): number | null {
    if (this.unsupported || !this.due.size) return null;
    return Math.max(0, ReadReceipts.gap - (now - this.lastAsked));
  }

  take(now: number): string[] {
    const ids = [...this.due].sort().slice(0, ReadReceipts.batch);
    for (const id of ids) this.due.delete(id);
    this.lastAsked = now;
    return ids;
  }

  record(got: ReadState[]) {
    for (const s of got) this.states.set(s.message_id, s);
  }

  /** An old hub without the route is not asked again; other failures wait for the next change. */
  failed(status?: number) {
    if (status === 404 || status === 405) {
      this.unsupported = true;
      this.due.clear();
    }
  }
}

export async function readStates(feed: string, ids: string[], ol?: number, manager?: string): Promise<ReadState[]> {
  const r = await api<{ states?: ReadState[] }>(larkPath(`/lark/conversations/${enc(feed)}/read-states`, ol, manager), { method: "POST", json: { message_ids: ids }, token: getToken() });
  return r.states ?? [];
}

export const statusOf = (e: unknown) => (e instanceof ApiError ? e.status : undefined);

// ── reactions ────────────────────────────────────────────

export interface LarkReaction {
  key: string;
  count: number;
  mine?: boolean;
  users?: string[];
}

export function reactionsOf(m: LarkMessage): LarkReaction[] {
  return (m.reactions ?? []).filter((r) => r && typeof r.key === "string" && r.count > 0);
}

/** My reaction `key` put on or taken off (what shows before the hub answers); keys compare without case. */
export function toggledReactions(rs: LarkReaction[], key: string, me: string): { reactions: LarkReaction[]; remove: boolean } {
  const i = rs.findIndex((r) => r.key.toLowerCase() === key.toLowerCase());
  const r = i >= 0 ? rs[i] : undefined;
  if (r?.mine) {
    const left = { ...r, count: r.count - 1, mine: false, users: (r.users ?? []).filter((u) => u !== me) };
    return { reactions: left.count > 0 ? rs.map((x, j) => (j === i ? left : x)) : rs.filter((_, j) => j !== i), remove: true };
  }
  if (r) return { reactions: rs.map((x, j) => (j === i ? { ...x, count: x.count + 1, mine: true, users: [...(x.users ?? []), me] } : x)), remove: false };
  return { reactions: [...rs, { key, count: 1, mine: true, users: [me] }], remove: false };
}

/** The quick row: the hub's quick reactions (recent first), each once, six of them (LarkQuickReactions.bar). */
export function quickBar(keys: string[], count = 6): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const k of keys) {
    const key = k.trim();
    if (!key || seen.has(key.toLowerCase())) continue;
    seen.add(key.toLowerCase());
    out.push(key);
    if (out.length === count) break;
  }
  return out;
}

export function react(messageID: string, key: string, remove: boolean, ol?: number, manager?: string): Promise<unknown> {
  return api(larkPath(`/lark/messages/${enc(messageID)}/reactions`, ol, manager), { method: "POST", json: { key, remove }, token: getToken() });
}

export interface EmojiCatalog {
  emojis: Record<string, { label?: string; url?: string }>;
  groups: { title: string; keys: string[] }[];
}

// by credential owner and manager ("": the default's): each manager reads its own Lark (docs/assistant/managers.md "Clients")
const catalogs = new Map<string, Promise<EmojiCatalog>>();
const quicks = new Map<string, Promise<string[]>>();

onCredentialChange(() => {
  catalogs.clear();
  quicks.clear();
});

/** Once per credential and manager; a failure is asked again next time. */
function readOnce<T>(cache: Map<string, Promise<T>>, manager: string | undefined, read: () => Promise<T>): Promise<T> {
  const key = `${credentialOwner()}\0${manager ?? ""}`;
  let p = cache.get(key);
  if (!p) {
    const created = read().catch((e) => {
      if (cache.get(key) === created) cache.delete(key);
      throw e;
    });
    p = created;
    cache.set(key, created);
  }
  return p;
}

/** Feishu's emoji (key → picture) of the Lark the chat's manager reads. */
export function emojiCatalog(manager?: string): Promise<EmojiCatalog> {
  return readOnce(catalogs, manager, () => api<Partial<EmojiCatalog>>(withManager("/lark/emojis", manager), { token: getToken() })
    .then((r) => ({ emojis: r.emojis ?? {}, groups: r.groups ?? [] })));
}

export function quickReactions(manager?: string): Promise<string[]> {
  return readOnce(quicks, manager, () => api<{ keys?: string[] }>(withManager("/lark/reactions/quick", manager), { token: getToken() }).then((r) => r.keys ?? []));
}

// ── profile ──────────────────────────────────────────────

export interface LarkProfileRef {
  id: string;
  name: string;
  avatar?: string;
  avatar_url?: string;
  bot?: boolean;
}

export interface LarkProfile {
  displayName?: string;
  enName?: string;
  alias?: string;
  groupNickname?: string;
  avatarUrl?: string;
  avatar_url?: string;
  description?: string;
  userType?: string;
  timezone?: string;
  customStatus?: { title?: string };
  relation?: { external?: boolean; tenantName?: string };
  fields?: { key: string; label?: string; value?: unknown; url?: string }[];
}

export function profile(userID: string, feed: string | undefined, ol?: number, manager?: string): Promise<LarkProfile> {
  return api<LarkProfile>(larkPath(`/lark/users/${enc(userID)}${feed ? `?feed_id=${enc(feed)}` : ""}`, ol, manager), { token: getToken() });
}

/** The 1:1 chat with someone (made when there is none yet). */
export async function directChat(userID: string, ol?: number, manager?: string): Promise<string> {
  const r = await api<{ feed_id?: string }>(larkPath(`/lark/users/${enc(userID)}/chat`, ol, manager), { method: "POST", json: {}, token: getToken() });
  if (!r.feed_id) throw new Error("no feed_id");
  return r.feed_id;
}

/** The rows of a profile card: each field with words to show (Feishu's labels for the usual keys), in order. */
export function profileRows(p: LarkProfile, labels: Record<string, string>): { label: string; value: string; url?: string }[] {
  const out: { label: string; value: string; url?: string }[] = [];
  for (const f of p.fields ?? []) {
    const value = typeof f.value === "string" ? f.value : typeof f.value === "number" ? String(f.value) : "";
    const label = f.label || labels[f.key] || "";
    if (!value.trim() || !label) continue;
    out.push({ label, value, url: safeWebURL(f.url) });
  }
  return out;
}

// ── drafts ───────────────────────────────────────────────

/** What was typed into a chat's box and not sent: the words, the message it quotes, who it @s. */
export interface LarkDraft {
  text: string;
  replyTo?: { id: string; sender_name?: string; text?: string };
  mentions?: LarkPerson[];
}

const DRAFT_PREFIX = "persona.lark-draft.";
const DRAFT_V2_PREFIX = `${DRAFT_PREFIX}v2:`;
const PENDING_MANAGER_SEGMENT = "pending";
const PENDING_MANAGER_PREFIX = `${PENDING_MANAGER_SEGMENT}:`;
type DraftStore = Pick<Storage, "getItem" | "setItem" | "removeItem">;

function store(): DraftStore | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

function fullStore(): Storage | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

function readPersistedDraftScope(): { base: string; hasPersisted: boolean; hasToken: boolean; hub: string; unshared: boolean } {
  let token = "";
  let deviceId = "";
  let epoch = "";
  let hub = "";
  try {
    token = typeof getToken === "function" ? getToken() : "";
    deviceId = storedCredentials().tokenId;
    epoch = credentialEpoch();
    hub = (globalThis.location?.origin ?? "") + BASE;
  } catch {
    // Blocked storage or minimal test environment: fall back to the in-memory credential partition.
  }
  const hasPersisted = Boolean(token || epoch || deviceId);
  return {
    base: hasPersisted ? fingerprint(JSON.stringify(["cred", hub, token, deviceId, epoch])) : "",
    hasPersisted,
    hasToken: Boolean(token),
    hub,
    unshared: unsharedCredentialEpoch(token, deviceId, epoch),
  };
}

const initialPersistedDraftBase = (() => {
  const { base, hasPersisted } = readPersistedDraftScope();
  return hasPersisted ? base : null;
})();

let trackedDraftOwner: string | null = null;
let trackedDraftBase: string | null = null;
let trackedDraftHasToken = false;
const departedDraftScopes = new Set<string>();
const retiredDraftScopes = new Map<string, number>();
interface MigratedPendingEntry {
  sourceKey: string;
  scope: string;
  snapshot: string;
}
const migratedFromPending = new Map<string, MigratedPendingEntry>();
let reconciledPendingScope: string | null = null;

function effectiveDraftScope(base: string): string {
  const retired = retiredDraftScopes.get(base);
  return retired ? fingerprint(JSON.stringify(["cred-retired", base, retired])) : base;
}

function hasPersistedDraftsForScope(scope: string, s: Storage | undefined = fullStore()): boolean {
  if (!s || !scope) return false;
  const prefix = `${DRAFT_V2_PREFIX}${scope}:`;
  try {
    if (typeof s.length !== "number" || typeof s.key !== "function") return true;
    for (let i = 0; i < s.length; i++) {
      const k = s.key(i);
      if (k && k.startsWith(prefix)) return true;
    }
    return false;
  } catch {
    // Blocked or unreadable storage: assume stale drafts may exist and retire defensively.
    return true;
  }
}

function purgeDraftsForScope(scope: string, s: Storage | undefined = fullStore()): void {
  if (!s || !scope) return;
  const prefix = `${DRAFT_V2_PREFIX}${scope}:`;
  try {
    const keys: string[] = [];
    for (let i = 0; i < s.length; i++) {
      const k = s.key(i);
      if (k && k.startsWith(prefix)) keys.push(k);
    }
    for (const k of keys) s.removeItem(k);
  } catch {
    // Blocked or read-only storage: the in-memory retired scope generation still isolates this tab.
  }
}

function retireDraftScope(base: string): void {
  if (!base) return;
  const active = effectiveDraftScope(base);
  purgeDraftsForScope(base);
  if (active !== base) purgeDraftsForScope(active);
  retiredDraftScopes.set(base, (retiredDraftScopes.get(base) ?? 0) + 1);
  migratedFromPending.clear();
  reconciledPendingScope = null;
}

function noteDraftCredentialChange(nextOwner: string): void {
  const { base, hasPersisted, hasToken, unshared } = readPersistedDraftScope();
  migratedFromPending.clear();
  reconciledPendingScope = null;
  if (trackedDraftOwner === null) {
    trackedDraftOwner = nextOwner;
    trackedDraftBase = hasPersisted ? base : null;
    trackedDraftHasToken = hasToken;
    // A local re-pair can fail to publish its epoch before the first owner notification here.
    if (hasToken && unshared && base === initialPersistedDraftBase) {
      retireDraftScope(base);
    } else if (initialPersistedDraftBase !== null && initialPersistedDraftBase !== base) {
      departedDraftScopes.add(initialPersistedDraftBase);
    }
    return;
  }
  if (nextOwner === trackedDraftOwner) return;
  const prevBase = trackedDraftBase;
  const prevHasToken = trackedDraftHasToken;
  if (prevBase) {
    if (prevHasToken && !hasToken) {
      // Signed out: purge the departed account's drafts so a later same-token re-pair cannot resurrect them
      // even if persona.credentialEpoch fails to persist.
      departedDraftScopes.add(prevBase);
      retireDraftScope(prevBase);
    } else if (hasToken && unshared && base === prevBase) {
      // Credential owner advanced while persisted scope stayed identical (same-token re-pair with failed
      // persona.credentialEpoch write): purge persisted drafts and bump the in-memory generation so an
      // unmounting composer cannot write old drafts back under the retired key.
      retireDraftScope(prevBase);
    } else if (base !== prevBase) {
      departedDraftScopes.add(prevBase);
    }
  }
  if (hasPersisted && hasToken && departedDraftScopes.has(base) && base !== prevBase) {
    retireDraftScope(base);
  }
  trackedDraftOwner = nextOwner;
  trackedDraftBase = hasPersisted ? base : null;
  trackedDraftHasToken = hasToken;
}

onCredentialChange(noteDraftCredentialChange);

/** Non-secret fingerprint of the active credential partition so drafts survive reloads for the same sign-in
 *  while staying isolated across account switches, re-pairs, and signed-out or cookie-only sessions. */
function draftCredentialScope(): string {
  const { base, hasPersisted, hasToken, hub, unshared } = readPersistedDraftScope();
  if (trackedDraftOwner === null) {
    try {
      const owner = typeof credentialOwner === "function" ? credentialOwner() : "";
      if (owner && trackedDraftOwner === null) {
        trackedDraftOwner = owner;
        trackedDraftBase = hasPersisted ? base : null;
        trackedDraftHasToken = hasToken;
        // Only a local pairing with an unshared epoch can leave this persisted partition stale.
        if (hasToken && unshared && hasPersistedDraftsForScope(base)) {
          retireDraftScope(base);
        }
      }
    } catch {
      // Minimal test environment.
    }
  }
  if (!hasPersisted) {
    let owner = "";
    try {
      owner = typeof credentialOwner === "function" ? credentialOwner() : "";
    } catch {
      owner = "";
    }
    return fingerprint(JSON.stringify(["anon", hub, owner]));
  }
  return effectiveDraftScope(base);
}

function currentKnownDefault(): string {
  try {
    return typeof knownDefaultManager === "function" ? knownDefaultManager().trim() : "";
  } catch {
    return "";
  }
}

function draftManagerSegment(manager?: string): string {
  const trimmed = manager?.trim();
  if (trimmed) return `m:${encodeURIComponent(trimmed)}`;
  const known = currentKnownDefault();
  if (known) return `m:${encodeURIComponent(known)}`;
  return PENDING_MANAGER_SEGMENT;
}

function draftKeyCredential(key: string): string | null {
  if (!key.startsWith(DRAFT_V2_PREFIX)) return null;
  const rest = key.slice(DRAFT_V2_PREFIX.length);
  const sep = rest.indexOf(":");
  return sep > 0 ? rest.slice(0, sep) : "";
}

function pendingDraftRemainder(key: string, scope: string): string | null {
  const prefix = `${DRAFT_V2_PREFIX}${scope}:${PENDING_MANAGER_PREFIX}`;
  return key.startsWith(prefix) ? key.slice(prefix.length) : null;
}

function settledTargetRemainder(key: string, scope: string, settledManager: string): string | null {
  const prefix = `${DRAFT_V2_PREFIX}${scope}:m:${encodeURIComponent(settledManager)}:`;
  return key.startsWith(prefix) ? key.slice(prefix.length) : null;
}

function serializeDraft(d: LarkDraft): string {
  return JSON.stringify({ text: d.text, replyTo: d.replyTo, mentions: d.mentions?.length ? d.mentions : undefined });
}

function parseDraft(raw: string | null): LarkDraft {
  try {
    const v = JSON.parse(raw ?? "null") as LarkDraft | null;
    if (!v || typeof v.text !== "string") return { text: "" };
    return { text: v.text, replyTo: v.replyTo?.id ? v.replyTo : undefined, mentions: Array.isArray(v.mentions) ? v.mentions : undefined };
  } catch {
    return { text: "" };
  }
}

function readStoredDraft(key: string, s: DraftStore | undefined): LarkDraft {
  try {
    return parseDraft(s?.getItem(key) ?? null);
  } catch {
    return { text: "" };
  }
}

function pendingMigration(targetKey: string, pendingKey: string, currentScope: string): MigratedPendingEntry | undefined {
  const entry = migratedFromPending.get(targetKey);
  return entry?.sourceKey === pendingKey && entry.scope === currentScope ? entry : undefined;
}

function isFreshlyMigratedTarget(targetKey: string, pendingKey: string, currentScope: string, s: DraftStore | undefined): boolean {
  const entry = pendingMigration(targetKey, pendingKey, currentScope);
  if (!entry) return false;
  try {
    return s?.getItem(targetKey) === entry.snapshot;
  } catch {
    return false;
  }
}

function migrateSinglePendingDraft(pendingKey: string, targetKey: string, currentScope: string, s: DraftStore | undefined): boolean {
  if (!s) return false;
  let rawPending: string | null;
  try {
    rawPending = s.getItem(pendingKey);
  } catch {
    return false;
  }
  if (rawPending === null) return true;
  const pending = parseDraft(rawPending);
  if (isEmptyDraft(pending)) {
    try {
      s.removeItem(pendingKey);
      return true;
    } catch {
      return false;
    }
  }
  let rawTarget: string | null;
  try {
    rawTarget = s.getItem(targetKey);
  } catch {
    return false;
  }
  const migration = pendingMigration(targetKey, pendingKey, currentScope);
  const payload = serializeDraft(pending);
  if (!isEmptyDraft(parseDraft(rawTarget)) && rawTarget !== migration?.snapshot) {
    // If the target gained independent edits after a partial migration, keep both edits.
    if (migration && payload !== migration.snapshot) return false;
    // A genuine pre-existing target draft wins; remove the superseded pending entry.
    try {
      s.removeItem(pendingKey);
      return true;
    } catch {
      return false;
    }
  }
  try {
    // Write the target before removing the source so quota/blocked storage errors keep the pending copy recoverable.
    if (rawTarget !== payload) s.setItem(targetKey, payload);
  } catch {
    return false;
  }
  migratedFromPending.set(targetKey, { sourceKey: pendingKey, scope: currentScope, snapshot: payload });
  try {
    s.removeItem(pendingKey);
    return true;
  } catch {
    return false;
  }
}

function migratePendingDrafts(settledManager: string, s: Storage | undefined = fullStore()): boolean {
  const targetManager = settledManager.trim();
  if (!s || !targetManager) return false;
  const currentScope = draftCredentialScope();
  const prefix = `${DRAFT_V2_PREFIX}${currentScope}:${PENDING_MANAGER_PREFIX}`;
  const targetPrefix = `${DRAFT_V2_PREFIX}${currentScope}:m:${encodeURIComponent(targetManager)}:`;
  let pendingKeys: string[];
  try {
    if (typeof s.length !== "number" || typeof s.key !== "function") return false;
    pendingKeys = [];
    for (let i = 0; i < s.length; i++) {
      const k = s.key(i);
      if (k && k.startsWith(prefix)) pendingKeys.push(k);
    }
  } catch {
    reconciledPendingScope = null;
    return false;
  }
  let allMigrated = true;
  for (const k of pendingKeys) {
    const targetKey = `${targetPrefix}${k.slice(prefix.length)}`;
    if (!migrateSinglePendingDraft(k, targetKey, currentScope, s)) {
      allMigrated = false;
    }
  }
  reconciledPendingScope = allMigrated ? `${currentScope}\0${targetManager}` : null;
  return allMigrated;
}

function reconcilePendingDrafts(s: Storage | undefined = fullStore()): void {
  const settled = currentKnownDefault();
  if (!settled) return;
  migratePendingDrafts(settled, s);
}

function ensurePendingDraftsReconciled(s: Storage | undefined = fullStore()): void {
  const settled = currentKnownDefault();
  if (!settled || !s) return;
  const currentScope = draftCredentialScope();
  if (reconciledPendingScope === `${currentScope}\0${settled}`) return;
  migratePendingDrafts(settled, s);
}

onDefaultManager(() => {
  reconciledPendingScope = null;
  migratedFromPending.clear();
  reconcilePendingDrafts();
});

// Reconcile any persisted pending drafts immediately when this lazy module loads after watchRoster() already settled.
reconcilePendingDrafts();

/** One draft per credential partition, resolved assistant manager (or non-colliding pending default), Feishu account, and chat. */
export const draftKey = (feed: string, ol?: number, manager?: string) => {
  const scope = draftCredentialScope();
  ensurePendingDraftsReconciled();
  return `${DRAFT_V2_PREFIX}${scope}:${draftManagerSegment(manager)}:${ol ?? 0}:${encodeURIComponent(feed)}`;
};

export function isEmptyDraft(d: LarkDraft): boolean {
  return !d.text.trim() && !d.replyTo;
}

export function loadDraft(key: string, s: DraftStore | undefined = store()): LarkDraft {
  const currentScope = draftCredentialScope();
  const keyCred = draftKeyCredential(key);
  if (keyCred !== null && keyCred !== currentScope) return { text: "" };
  const defaultStore = fullStore();
  if (s && s === defaultStore) ensurePendingDraftsReconciled(defaultStore);
  const loaded = readStoredDraft(key, s);
  const settled = currentKnownDefault();
  const targetRest = settled && keyCred === currentScope ? settledTargetRemainder(key, currentScope, settled) : null;
  if (targetRest !== null) {
    const pendingKey = `${DRAFT_V2_PREFIX}${currentScope}:${PENDING_MANAGER_PREFIX}${targetRest}`;
    if (!isEmptyDraft(loaded) && !isFreshlyMigratedTarget(key, pendingKey, currentScope, s)) return loaded;
    const pending = readStoredDraft(pendingKey, s);
    if (!isEmptyDraft(pending)) {
      // A failed retry can leave the latest edits only in the pending copy.
      return migrateSinglePendingDraft(pendingKey, key, currentScope, s) ? readStoredDraft(key, s) : pending;
    }
  }
  return loaded;
}

/** Keeps the draft (an empty one removes it). */
export function saveDraft(key: string, d: LarkDraft, s: DraftStore | undefined = store()) {
  const currentScope = draftCredentialScope();
  const keyCred = draftKeyCredential(key);
  if (keyCred !== null && keyCred !== currentScope) return;
  const defaultStore = fullStore();
  if (s && s === defaultStore) ensurePendingDraftsReconciled(defaultStore);
  const pendingRest = pendingDraftRemainder(key, currentScope);
  if (pendingRest !== null) {
    const settled = currentKnownDefault();
    if (settled) {
      const targetKey = `${DRAFT_V2_PREFIX}${currentScope}:m:${encodeURIComponent(settled)}:${pendingRest}`;
      const freshMigrated = isFreshlyMigratedTarget(targetKey, key, currentScope, s);
      if (isEmptyDraft(d)) {
        if (freshMigrated) {
          try {
            s?.removeItem(targetKey);
            migratedFromPending.delete(targetKey);
          } catch {
            // blocked storage: leave consistent
          }
        }
        try { s?.removeItem(key); } catch { /* ignore */ }
        return;
      }
      const targetEmpty = isEmptyDraft(readStoredDraft(targetKey, s));
      if (targetEmpty || freshMigrated) {
        const payload = serializeDraft(d);
        try {
          // Write the target before deleting the pending entry so a failed write never drops the only copy.
          s?.setItem(targetKey, payload);
          migratedFromPending.delete(targetKey);
        } catch {
          reconciledPendingScope = null;
          try {
            if (s?.getItem(key) !== payload) s?.setItem(key, payload);
          } catch {
            // keep any previously persisted pending copy untouched
          }
          return;
        }
        try { s?.removeItem(key); } catch { reconciledPendingScope = null; }
        return;
      }
      // Genuine pre-existing target draft wins; remove the superseded pending entry.
      try { s?.removeItem(key); } catch { reconciledPendingScope = null; }
      return;
    }
    reconciledPendingScope = null;
  }
  const settled = currentKnownDefault();
  const targetRest = settled && keyCred === currentScope ? settledTargetRemainder(key, currentScope, settled) : null;
  const lingeringPendingKey = targetRest !== null ? `${DRAFT_V2_PREFIX}${currentScope}:${PENDING_MANAGER_PREFIX}${targetRest}` : null;
  const payload = isEmptyDraft(d) ? null : serializeDraft(d);
  try {
    if (payload === null) s?.removeItem(key);
    else s?.setItem(key, payload);
    migratedFromPending.delete(key);
    if (lingeringPendingKey) {
      try { s?.removeItem(lingeringPendingKey); } catch { /* ignore */ }
    }
  } catch {
    if (!s || !lingeringPendingKey || payload === null) return;
    // Refresh an existing pending copy so reopening does not restore older text or quotes.
    try {
      const previous = s.getItem(lingeringPendingKey);
      if (previous !== null && previous !== payload) s.setItem(lingeringPendingKey, payload);
    } catch {
      // Keep the last persisted copy if neither location is writable.
    }
  }
}
