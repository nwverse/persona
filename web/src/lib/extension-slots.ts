// One list of extension places per manager. The feed cache supplies the hub and sign-in partition.
// A known manager can draw its snapshot before hello, then refresh on reconnect or when its places change.
import { useEffect, useMemo, useSyncExternalStore } from "react";
import { flushSync } from "react-dom";
import { accessLost } from "./extension-visit";
import { credentialOwner, subscribeCredentialOwner } from "./api";
import { extIdOf, hubHasExt } from "./extension-api";
import { applyBadge, inboxItemPlace, placeOf, placesOf, uiPlaces, type BadgeEvent, type SlotName, type UIPlace } from "./extension-ui-slots";
import { feedCacheScope, scopedKey } from "./feed-cache";
import { knownDefaultManager, messageManager, useKnownDefault } from "./manager-choice";
import { isResumed } from "./reconnect";
import { signInPreservationState, subscribeSignInPreservation } from "./sign-in-preservation";
import { safeUiPage } from "./settings/safe-ui";
import { getState, onAppSocket, onHubEvent, useStore } from "./store";

/** Whether the hub has UI slots: extension_ui_slots (#1844), or plugin_ui_slots before it. */
export const hasSlots = (features: string[]) => !safeUiPage && hubHasExt(features, "ui_slots");

/** "Show badge in navigation" (#53043) as the owner just set it, drawn over the hub's list and never kept. Once the hub
 *  took it (`saved`), the next list ends it, or the next event about it when that list could not be read. */
interface NavBadgeChoice {
  extension: string;
  on: boolean;
  saved?: boolean;
}

interface SlotSnapshot {
  places: UIPlace[];
  loaded: boolean;
  installation?: number;
  choices: NavBadgeChoice[];
  /** The list `retire` dropped, until the next one: an extension's page goes on showing what it said of the preference. */
  retired?: UIPlace[];
}

interface Bucket {
  key: string | null;
  snapshot: SlotSnapshot;
  askedAt?: number;
  pending?: { badges: BadgeEvent[] };
}

const EMPTY: SlotSnapshot = { places: [], loaded: false, choices: [] };
const UNSUPPORTED: SlotSnapshot = { ...EMPTY, loaded: true };
const buckets = new Map<string, Bucket>();
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((listener) => listener());
let started = false;
let installation = 0;
let hidden = false;
let disconnected = false;
let authRequired = false;

// Discovery carries no installation id. A registry change (assistant_pages) retires the
// whole manager generation before any replacement read, even for a same-version reinstall.
function retire(bucket: Bucket) {
  const { places, loaded, choices, retired } = bucket.snapshot;
  bucket.pending = undefined;
  bucket.snapshot = { ...EMPTY, choices, retired: loaded ? places : retired, installation: ++installation };
  try { if (bucket.key) localStorage.removeItem(bucket.key); } catch { /* storage disabled */ }
}

function suspend() {
  for (const bucket of buckets.values()) retire(bucket);
  flushSync(emit);
}

function keptPlaces(key: string | null): UIPlace[] {
  if (!key) return EMPTY.places;
  try {
    const list: unknown = JSON.parse(localStorage.getItem(key) ?? "null");
    return Array.isArray(list)
      ? list.filter((u) => u && [u.extension, u.id, u.title, u.placement].every((v) => typeof v === "string")).map(placeOf)
      : EMPTY.places;
  } catch {
    return EMPTY.places;
  }
}

function bucketFor(manager: string): Bucket {
  let bucket = buckets.get(manager);
  if (!bucket) {
    const key = scopedKey(feedCacheScope(), `ext-places:${manager}`);
    bucket = { key, snapshot: { ...EMPTY, places: keptPlaces(key) } };
    buckets.set(manager, bucket);
  }
  return bucket;
}

function publish(bucket: Bucket, snapshot: SlotSnapshot) {
  bucket.snapshot = snapshot;
  try {
    if (bucket.key) localStorage.setItem(bucket.key, JSON.stringify(snapshot.places));
  } catch {
    // The live list still works when storage is full or disabled.
  }
  emit();
}

function draw(bucket: Bucket, choices: NavBadgeChoice[]) {
  bucket.snapshot = { ...bucket.snapshot, choices };
  emit();
}

/** The choices left by these events: one the hub took ends when an event says its extension's preference. */
function undecided(choices: NavBadgeChoice[], events: BadgeEvent[]) {
  const said = (extension: string) => events.some((ev) => ev.extension === extension && typeof ev.badge_off === "boolean");
  const left = choices.filter((c) => !c.saved || !said(c.extension));
  return left.length === choices.length ? choices : left;
}

/** These choices with a new one first, over an earlier one the hub took and nothing has settled: that one shows again when
 *  the new one fails. */
function withNewest(choice: NavBadgeChoice, choices: NavBadgeChoice[]) {
  return [choice, ...choices.filter((c) => c.extension !== choice.extension || c.saved)];
}

/** Draws an extension's "Show badge in navigation" as chosen, and returns what to call with whether the hub took it. The
 *  hub's answer can be older than an event that is already here, so it decides nothing itself: a list asked for after it
 *  does. An answer ends its own choice only, never a later one or, after a new sign-in, one in the new buckets. */
export function chooseNavBadge(manager: string, extension: string, on: boolean) {
  const bucket = bucketFor(manager);
  const choice: NavBadgeChoice = { extension, on };
  draw(bucket, withNewest(choice, bucket.snapshot.choices));
  return (saved: boolean) => {
    // safe mode reads no list: the page's details have the answer
    if (!saved || safeUiPage) return draw(bucket, bucket.snapshot.choices.filter((c) => c !== choice));
    choice.saved = true;
    if (buckets.get(manager) !== bucket) return;
    bucket.pending = undefined; // a read under way may be older than the answer
    refreshBucket(manager, bucket);
  };
}

function refreshBucket(manager: string, bucket: Bucket, changed = false) {
  if (hidden || disconnected || authRequired || globalThis.navigator?.onLine === false) return;
  if (changed) {
    retire(bucket);
    bucket.askedAt = Date.now();
    flushSync(emit);
  }
  const { features } = getState();
  if (!hasSlots(features)) {
    if (features.length && bucket.snapshot !== UNSUPPORTED) {
      bucket.pending = undefined;
      bucket.askedAt = undefined;
      publish(bucket, UNSUPPORTED);
    }
    return;
  }
  const owner = credentialOwner();
  const pending = { badges: [] as BadgeEvent[] };
  bucket.pending = pending;
  bucket.askedAt = Date.now();
  uiPlaces("", undefined, undefined, manager).then(
    (list) => {
      if (bucket.pending !== pending || owner !== credentialOwner()) return;
      bucket.pending = undefined;
      // Pushes received during this read are newer than the list the request started from.
      flushSync(() => publish(bucket, { places: pending.badges.reduce(applyBadge, list), loaded: true,
        choices: bucket.snapshot.choices.filter((c) => !c.saved),
        installation: bucket.snapshot.installation ?? ++installation }));
    },
    (error) => {
      if (bucket.pending !== pending) return;
      bucket.pending = undefined;
      if (accessLost(error)) {
        retire(bucket);
        flushSync(emit);
      } else {
        draw(bucket, undecided(bucket.snapshot.choices, pending.badges));
      }
    },
  );
}

/** Refreshes every requested manager, including those whose first read is still in flight. */
export function refreshExtensionPlaces() {
  for (const [manager, bucket] of buckets) refreshBucket(manager, bucket, true);
}

function start() {
  if (safeUiPage || started || typeof window === "undefined") return;
  started = true;
  credentialOwner();
  subscribeCredentialOwner(() => {
    for (const bucket of buckets.values()) retire(bucket);
    buckets.clear();
    emit();
  });
  window.addEventListener("pagehide", () => { hidden = true; suspend(); });
  window.addEventListener("offline", suspend);
  function requireSignIn() {
    authRequired = true;
    suspend();
  }
  function signedIn() {
    if (!authRequired) return;
    authRequired = false;
    refreshExtensionPlaces();
  }
  window.addEventListener("persona:edge-auth-expired", requireSignIn);
  window.addEventListener("persona:edge-auth-recovered", signedIn);
  subscribeSignInPreservation(() => {
    if (signInPreservationState().required) requireSignIn();
  });
  window.addEventListener("online", refreshExtensionPlaces);
  window.addEventListener("pageshow", (event) => {
    if (!hidden && !event.persisted) return;
    hidden = false;
    refreshExtensionPlaces();
  });
  onAppSocket((connected) => {
    disconnected = !connected;
    if (disconnected) suspend();
  });
  let helloVersion = getState().version;
  onHubEvent("hello", (msg) => {
    disconnected = false;
    authRequired = false;
    const version = String(msg.server_version ?? "");
    const same = version === helloVersion;
    helloVersion = version;
    if (!isResumed(msg) || !same || [...buckets.values()].some((bucket) => !bucket.snapshot.loaded)) refreshExtensionPlaces();
  });
  const badge = (msg: Record<string, unknown>) => {
    if (msg.invalidate) return;
    const bucket = buckets.get(messageManager(msg));
    if (!bucket) return;
    const ev = { ...(msg as unknown as BadgeEvent), extension: extIdOf(msg) };
    bucket.pending?.badges.push(ev);
    const places = applyBadge(bucket.snapshot.places, ev);
    const choices = bucket.pending ? bucket.snapshot.choices : undecided(bucket.snapshot.choices, [ev]);
    if (places !== bucket.snapshot.places || choices !== bucket.snapshot.choices) {
      publish(bucket, { ...bucket.snapshot, places, choices });
    }
  };
  onHubEvent("extension_ui", badge);
  onHubEvent("assistant_pages", (msg) => {
    const manager = messageManager(msg);
    const bucket = buckets.get(manager);
    if (bucket) refreshBucket(manager, bucket, true);
  });
  onHubEvent("extension_auth", (msg) => {
    const manager = messageManager(msg);
    const bucket = buckets.get(manager);
    if (bucket) refreshBucket(manager, bucket, true);
  });
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState !== "visible") return;
    for (const [manager, bucket] of buckets) {
      if (Date.now() - (bucket.askedAt ?? 0) > 60_000) refreshBucket(manager, bucket);
    }
  });
}

const subscribe = (listener: () => void) => {
  start();
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};

function useSlotSnapshot(manager?: string): SlotSnapshot {
  const defaultId = useKnownDefault();
  const on = useStore((s) => safeUiPage ? false : s.features.length ? hasSlots(s.features) : null);
  const target = on === false ? undefined : manager ?? defaultId;
  const snapshot = useSyncExternalStore(subscribe, () => target ? bucketFor(target).snapshot : EMPTY, () => EMPTY);
  useEffect(() => {
    if (!on || !target) return;
    const bucket = bucketFor(target);
    if (bucket.askedAt === undefined) refreshBucket(target, bucket);
  }, [on, target, snapshot]);
  return on === false ? UNSUPPORTED : snapshot;
}

const subscribePassive = (listener: () => void) => {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};

/** One slot's places, with a choice just made for an extension's nav_pages in place of the hub's word. */
function slotPlaces(places: UIPlace[], choices: NavBadgeChoice[], placement: SlotName): UIPlace[] {
  const list = placesOf(places, placement);
  if (placement !== "nav_page" || !choices.length) return list;
  return list.map((u) => {
    const choice = choices.find((c) => c.extension === u.extension);
    return choice ? { ...u, badge_off: !choice.on } : u;
  });
}

/** Side-effect-free read of already-loaded/cached extension places without starting network refreshes. */
export function useLoadedExtensionSlot(placement: SlotName, manager?: string): UIPlace[] {
  const defaultId = useKnownDefault();
  const on = useStore((s) => (safeUiPage ? false : s.features.length ? hasSlots(s.features) : null));
  const target = on === false ? undefined : manager ?? defaultId;
  const snapshot = useSyncExternalStore(
    subscribePassive,
    () => (target ? bucketFor(target).snapshot : EMPTY),
    () => EMPTY,
  );
  const { places, choices } = snapshot;
  return useMemo(() => (on === false ? [] : slotPlaces(places, choices, placement)), [on, places, choices, placement]);
}

/** The places of one slot, in the hub's order, for the named manager or the resolved default. */
export function useExtensionSlot(placement: SlotName, manager?: string): UIPlace[] {
  const { places, choices } = useSlotSnapshot(manager);
  return useMemo(() => slotPlaces(places, choices, placement), [places, choices, placement]);
}

/** An extension's "Show badge in navigation" as navigation has it, without a request; undefined while the hub's list has
 *  no page of it (not read yet, or the extension is off). */
export function useNavBadge(extension: string, manager: string): boolean | undefined {
  const { places, loaded, choices, retired } = useSyncExternalStore(
    subscribePassive,
    () => buckets.get(manager)?.snapshot ?? EMPTY,
    () => EMPTY,
  );
  const page = (loaded ? places : retired)?.find((u) => u.extension === extension && u.placement === "nav_page");
  return choices.find((c) => c.extension === extension)?.on ?? (page && !page.badge_off);
}

/** One place by extension and id, for the named manager or the resolved default. */
export function useExtensionPlace(extension: string, id: string, manager?: string): UIPlace | undefined {
  return useExtensionPlaceLookup(manager)(extension, id);
}

/** Full discovery, including subpages that have no sidebar entry. */
export function useExtensionPlaceLookup(manager?: string) {
  const { places, installation, loaded } = useSlotSnapshot(manager);
  // Keep the generation next to discovery, never in persisted or extension-supplied metadata.
  return useMemo(() => {
    function find(extension: string, id: string) {
      return places.find((u) => u.extension === extension && u.id === id);
    }
    return Object.assign(find, { installation, rediscovering: installation !== undefined && !loaded });
  }, [places, installation, loaded]);
}

/** Whether the hub has answered for this manager, or announced that it has no UI slots. */
export function useExtensionPlacesLoaded(manager?: string): boolean {
  return useSlotSnapshot(manager).loaded;
}

/** The extension page that draws this connector's inbox items, from the item's manager's places. */
export function useInboxItemPlace(source?: string, manager?: string): UIPlace | undefined {
  const items = useExtensionSlot("inbox_item", manager);
  return useMemo(() => inboxItemPlace(items, source), [items, source]);
}

/** One place as already discovered (no request, no subscription): what a press reads at once, inside the user's gesture
 *  (an action's upload, lib/extension-upload.ts). */
export function knownPlace(extension: string, id: string, manager?: string): UIPlace | undefined {
  const target = manager || knownDefaultManager();
  return target ? buckets.get(target)?.snapshot.places.find((u) => u.extension === extension && u.id === id) : undefined;
}
