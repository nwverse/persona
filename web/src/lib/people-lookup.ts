// Client-side batching, TTL cache, and React subscription for the people_lookup extension point
// (docs/extensions/extensions.md "Looking up people"). Mirrors lib/path-presence.ts:
//   - Only queries when the hub advertises `people_lookup` AND GET /api/v1/people-lookup/state says available.
//   - Never queries while a reply is streaming (callers pass empty/disabled queries while streaming).
//   - Debounces bursts across rendered messages into bounded batches (<= 30 queries) and remembers positive + short negative hits.
import { useEffect, useMemo, useSyncExternalStore } from "react";
import { api, onCredentialChange } from "./api";
import {
  codePointLength,
  MAX_PEOPLE_LOOKUP_QUERY_CODE_POINTS,
  normalizePeopleLookupPrefixes,
  sourcelessPersonaPersonID,
} from "./person-refs";
import { isResumed } from "./reconnect";
import { getState, hubHas, onHubEvent } from "./store";

export type PeopleLookupField = { label: string; value: string };

export type PeopleLookupAction = {
  kind: "open_url" | "copy_id" | "open_chat";
  label: string;
  url?: string;
  value?: string;
  messaging_source?: string;
  user_id?: string;
};

export type ResolvedPerson = {
  query: string;
  extension: string;
  contribution: string;
  id: string;
  name: string;
  handle?: string;
  subtitle?: string;
  avatar_url?: string;
  url?: string;
  source_label: string;
  card_fields?: PeopleLookupField[];
  actions?: PeopleLookupAction[];
  has_card?: boolean;
};

export type PeopleLookupCard = {
  found: boolean;
  extension?: string;
  contribution?: string;
  id?: string;
  name?: string;
  handle?: string;
  subtitle?: string;
  avatar_url?: string;
  url?: string;
  source_label?: string;
  card_fields?: PeopleLookupField[];
  actions?: PeopleLookupAction[];
};

type PeopleLookupState = {
  available: boolean;
  supports_sourceless_uri?: boolean;
  providers: { extension: string; contribution: string; name: string; prefixes?: string[] }[];
};

const POSITIVE_TTL = 5 * 60e3;
const NEGATIVE_TTL = 60e3;
const STATE_TTL = 60e3;
const BATCH = 30;
const WAIT = 60;
const CAP = 2000;

type Entry = { person: ResolvedPerson | null; at: number };

const known = new Map<string, Entry>();
const waiting = new Set<string>();
const asking = new Set<string>();
const listeners = new Set<() => void>();
let timer: ReturnType<typeof setTimeout> | undefined;
let generation = 0;

let stateCache: { value: PeopleLookupState; at: number } | null = null;
let statePromise: Promise<PeopleLookupState> | null = null;
let cachedPrefixesKey = "";
let cachedPrefixes: readonly string[] = [];

function prefixesFromState(st: PeopleLookupState): string[] {
  if (!st.available || !st.providers.length) return [];
  return normalizePeopleLookupPrefixes(st.providers.flatMap((p) => p.prefixes ?? []));
}

function updateCachedPrefixes(st: PeopleLookupState) {
  const next = prefixesFromState(st);
  const nextKey = next.join(",");
  if (nextKey !== cachedPrefixesKey) {
    cachedPrefixesKey = nextKey;
    cachedPrefixes = next;
    notify();
  }
}

/** Return the sorted provider-declared shorthand prefixes currently known from `/people-lookup/state`. */
export function peopleLookupPrefixes(): readonly string[] {
  return cachedPrefixes;
}

/** Subscribe to active provider-declared shorthand prefixes from `GET /api/v1/people-lookup/state`.
 *  Probes `/people-lookup/state` on demand when `enabled` is true and the hub advertises `people_lookup`. */
export function usePeopleLookupPrefixes(enabled: boolean): readonly string[] {
  const key = useSyncExternalStore(
    subscribe,
    () => (enabled ? cachedPrefixesKey : ""),
    () => "",
  );
  useEffect(() => {
    if (!enabled || !hasPeopleLookupFeature()) return;
    const probe = () => {
      void ensureAvailable();
    };
    probe();
    return subscribe(probe);
  }, [enabled]);
  return useMemo(() => (enabled && key ? cachedPrefixes : EMPTY_QUERIES), [enabled, key]);
}

function notify() {
  listeners.forEach((fn) => fn());
}

function subscribe(fn: () => void) {
  listeners.add(fn);
  return () => {
    listeners.delete(fn);
  };
}

function isFresh(entry: Entry | undefined, now: number): boolean {
  if (!entry) return false;
  return now - entry.at < (entry.person ? POSITIVE_TTL : NEGATIVE_TTL);
}

function bound(now: number) {
  if (known.size <= CAP) return;
  for (const [k, v] of known) {
    if (!isFresh(v, now)) known.delete(k);
  }
  for (const k of known.keys()) {
    if (known.size <= CAP) break;
    known.delete(k);
  }
}

function hasPeopleLookupFeature(): boolean {
  return hubHas(getState().features, "people_lookup");
}

async function ensureAvailable(): Promise<boolean> {
  if (!hasPeopleLookupFeature()) return false;
  const now = Date.now();
  if (stateCache && now - stateCache.at < STATE_TTL) {
    return stateCache.value.available;
  }
  if (!statePromise) {
    const gen = generation;
    statePromise = api<PeopleLookupState>("/people-lookup/state")
      .then((res) => {
        const normalized: PeopleLookupState = {
          available: Boolean(res?.available),
          supports_sourceless_uri: Boolean(res?.supports_sourceless_uri),
          providers: Array.isArray(res?.providers) ? res.providers : [],
        };
        if (gen === generation) {
          stateCache = { value: normalized, at: Date.now() };
          updateCachedPrefixes(normalized);
        }
        return normalized;
      })
      .catch(() => {
        const fallback: PeopleLookupState = { available: false, providers: [] };
        if (gen === generation) {
          stateCache = { value: fallback, at: Date.now() };
          updateCachedPrefixes(fallback);
        }
        return fallback;
      })
      .finally(() => {
        statePromise = null;
      });
  }
  const st = await statePromise;
  return st.available;
}

export function askPeople(queries: string[]) {
  if (!queries.length || !hasPeopleLookupFeature()) return;
  const now = Date.now();
  let added = false;
  for (const q of queries) {
    if (!q || asking.has(q) || isFresh(known.get(q), now)) continue;
    waiting.add(q);
    added = true;
  }
  if (added && !timer) {
    timer = setTimeout(flush, WAIT);
  }
}

function flush() {
  timer = undefined;
  const batchAll = [...waiting];
  waiting.clear();
  if (!batchAll.length) return;
  void runBatches(batchAll);
}

async function runBatches(batchAll: string[]) {
  const gen = generation;
  const ok = await ensureAvailable();
  if (gen !== generation) return;
  if (!ok) {
    const at = Date.now();
    for (const q of batchAll) {
      known.set(q, { person: null, at });
    }
    return;
  }
  for (let i = 0; i < batchAll.length; i += BATCH) {
    void resolveBatch(batchAll.slice(i, i + BATCH));
  }
}

async function resolveBatch(queries: string[]) {
  const gen = generation;
  queries.forEach((q) => asking.add(q));
  const supportsSourceless = Boolean(stateCache?.value.supports_sourceless_uri);
  // Rolling-upgrade compatibility (new client -> older hub): older hubs do not rewrite
  // source-less `persona://person/<id>` URIs before calling pre-upgrade providers, so fall
  // back to sending the bare `<id>` on the wire and map responses back to the original query key.
  // Also guard the final wire query against the hub's 128-rune limit so one overlong query
  // (for example passed directly to `askPeople`) is skipped instead of failing the entire batch.
  const wireByOrig = new Map<string, string>();
  const wireQueries: string[] = [];
  const wireSeen = new Set<string>();
  for (const q of queries) {
    const bare = !supportsSourceless ? sourcelessPersonaPersonID(q) : null;
    const wq = (bare ?? q).trim();
    if (!wq || codePointLength(wq) > MAX_PEOPLE_LOOKUP_QUERY_CODE_POINTS || /[\r\n\0]/.test(wq)) {
      continue;
    }
    wireByOrig.set(q, wq);
    if (!wireSeen.has(wq)) {
      wireSeen.add(wq);
      wireQueries.push(wq);
    }
  }
  let matched: Map<string, ResolvedPerson> | undefined;
  if (wireQueries.length === 0) {
    matched = new Map();
  } else {
    try {
      const res = await api<{ matches?: ResolvedPerson[] }>("/people-lookup/resolve", {
        method: "POST",
        json: { queries: wireQueries },
      });
      matched = new Map((res?.matches ?? []).map((m) => [m.query, m]));
    } catch {
      // Transient failure: do not permanently mark as absent; keep plain text until next attempt.
    }
  }
  if (gen !== generation) return;
  const at = Date.now();
  let changed = false;
  for (const q of queries) {
    asking.delete(q);
    if (!matched) continue;
    const wq = wireByOrig.get(q);
    const rawHit = wq ? matched.get(wq) : undefined;
    const next = rawHit ? (rawHit.query === q ? rawHit : { ...rawHit, query: q }) : null;
    const prev = known.get(q)?.person;
    known.delete(q);
    known.set(q, { person: next, at });
    if (prev?.id !== next?.id || prev?.name !== next?.name || prev?.avatar_url !== next?.avatar_url || prev?.extension !== next?.extension) {
      changed = true;
    }
  }
  bound(at);
  if (changed) notify();
}

/** Return the currently cached ResolvedPerson for `query`, or undefined when unknown / unmatched. */
export function resolvedPerson(query: string): ResolvedPerson | undefined {
  return known.get(query)?.person ?? undefined;
}

/** Whether any people_lookup resolution requests are queued or in flight. */
export function hasPendingPeopleLookup(): boolean {
  return Boolean(timer) || waiting.size > 0 || asking.size > 0 || Boolean(statePromise);
}

/** Fetch on-demand full profile card for a resolved person. */
export async function fetchPersonCard(
  person: Pick<ResolvedPerson, "extension" | "contribution" | "id">,
  signal?: AbortSignal,
): Promise<PeopleLookupCard> {
  return api<PeopleLookupCard>("/people-lookup/card", {
    method: "POST",
    json: {
      extension: person.extension,
      contribution: person.contribution,
      id: person.id,
    },
    signal,
  });
}

const EMPTY_QUERIES: string[] = [];

/** React hook: triggers batched async resolution for `queries` when `enabled` is true and returns a stable key
 *  whenever any of `queries` resolves to a person. Returns the same empty array reference when nothing matched so
 *  downstream memos (such as streaming Markdown chunks) never invalidate on settle when there are zero hits. */
export function usePeopleLookup(enabled: boolean, queries: string[]) {
  const unique = useMemo(() => {
    if (!enabled || !queries.length) return EMPTY_QUERIES;
    return [...new Set(queries)];
  }, [enabled, queries]);

  const signature = useSyncExternalStore(
    subscribe,
    () => {
      if (!unique.length) return "";
      const hits: string[] = [];
      for (const q of unique) {
        const p = known.get(q)?.person;
        if (p) hits.push(`${q}\x1f${p.extension}\x1f${p.contribution}\x1f${p.id}\x1f${p.name}\x1f${p.avatar_url ?? ""}`);
      }
      return hits.join("\n");
    },
    () => "",
  );

  useEffect(() => {
    if (!enabled || !unique.length) return;
    const ask = () => askPeople(unique);
    ask();
    // Re-query when cached entries are invalidated (provider change, non-resumed reconnect, credential switch).
    return subscribe(ask);
  }, [enabled, unique]);

  const resolvedQueries = useMemo(() => {
    if (!signature) return EMPTY_QUERIES;
    const matched = unique.filter((q) => Boolean(known.get(q)?.person));
    return matched.length ? matched : EMPTY_QUERIES;
  }, [signature, unique]);

  return { key: signature, resolvedQueries };
}

/** Drop all cached state when providers change, on reconnect, or when credentials switch. */
export function resetPeopleLookup() {
  generation++;
  if (timer) {
    clearTimeout(timer);
    timer = undefined;
  }
  known.clear();
  waiting.clear();
  asking.clear();
  stateCache = null;
  statePromise = null;
  cachedPrefixesKey = "";
  cachedPrefixes = [];
  notify();
}

onHubEvent("people_lookup_changed", resetPeopleLookup);
onHubEvent("hello", (msg) => {
  if (!isResumed(msg)) {
    // Non-resumed reconnect may have missed people_lookup_changed broadcasts while offline.
    resetPeopleLookup();
    return;
  }
  stateCache = null;
  statePromise = null;
});
onCredentialChange(resetPeopleLookup);
