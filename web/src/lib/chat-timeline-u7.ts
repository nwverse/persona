// U7 chat timeline causal ordering and convergence (docs/review/ux-invariants.md, spec/fixtures/chat-timeline/README.md).
// Pure deterministic model shared by the live Assistant feed/transcript merge and the cross-client contract replay:
// effective causal sequence, unified nanosecond/millisecond time key with Unknown timestamps, unanchored/missing-anchor
// hold, anchor resolution, settled fallback, clear floor clipping (exclusive wire clear_floor_seq + 1 mapping),
// branch rewind atomic replacement, optimistic echo reconciliation and out-of-band surface separation.
import { timeNs } from "./times";

export const U7_NS_PER_MS = 1_000_000n;

export type U7TimeValue = number | bigint | string | null | undefined;
export type U7CausalValue = number | bigint | string | null | undefined;

export interface U7TimestampFields {
  at_ns?: U7TimeValue;
  at_ms?: U7TimeValue;
  /** RFC3339 wire timestamp used by the live Web records (`Item.ts`, `FeedItem.at`); absent on contract records. */
  at?: string | null;
}

export interface U7Item extends U7TimestampFields {
  id: string;
  role: "user" | "assistant";
  turn: number;
  causal_seq?: U7CausalValue;
}

export interface U7FeedCard extends U7TimestampFields {
  id: string;
  kind?: string;
  causal_seq?: U7CausalValue;
  causal_epoch?: U7CausalValue;
  turn_id?: string | null;
  after_item_id?: string | null;
}

export interface U7OptimisticBubble extends U7TimestampFields {
  id: string;
  echo_of: string;
  turn: number;
  causal_seq?: U7CausalValue;
}

export interface U7OutOfBand {
  surface: "dock" | "tray" | "decision" | "plan" | (string & {});
  id: string;
}

export const U7_OUT_OF_BAND_SURFACES: readonly U7OutOfBand["surface"][] = ["dock", "tray", "decision", "plan"];

export interface U7InitialState {
  transcript?: readonly U7Item[];
  feed?: readonly U7FeedCard[];
  held?: readonly string[];
  resolved?: readonly string[];
  settled?: readonly string[];
  clear_floor?: number;
  optimistic?: readonly U7OptimisticBubble[];
  out_of_band?: readonly U7OutOfBand[];
}

export interface U7HubInfo {
  causal_fields: boolean;
  clock_skew?: "none" | "hub_behind_node" | "node_behind_hub" | (string & {});
}

export interface U7EventBase {
  checkpoint?: string;
}

export type U7Event =
  | (U7EventBase & { type: "hub_emits_feed"; card: U7FeedCard })
  | (U7EventBase & { type: "node_emits_user_item"; item: U7Item })
  | (U7EventBase & { type: "node_emits_assistant_item"; item: U7Item })
  | (U7EventBase & { type: "deliver_ws_feed"; id: string })
  | (U7EventBase & { type: "deliver_ws_item"; id: string })
  | (U7EventBase & { type: "disconnect" })
  | (U7EventBase & { type: "reconnect" })
  | (U7EventBase & { type: "catch_up_feed"; ids: readonly string[] })
  | (U7EventBase & { type: "catch_up_items"; ids: readonly string[] })
  | (U7EventBase & { type: "prepend_transcript_page"; items: readonly U7Item[] })
  | (U7EventBase & { type: "prepend_feed_page"; cards: readonly U7FeedCard[] })
  | (U7EventBase & { type: "deliver_optimistic_bubble"; bubble: U7OptimisticBubble })
  | (U7EventBase & { type: "user_send_accepted"; id: string })
  | (U7EventBase & { type: "echo_user_item"; item: U7Item })
  | (U7EventBase & { type: "resolve_anchor"; id: string })
  | (U7EventBase & { type: "settle_fallback"; id: string })
  | (U7EventBase & { type: "clear_floor"; seq: number })
  | (U7EventBase & { type: "branch_rewind"; to_turn: number; replacement: { items: readonly U7Item[]; cards: readonly U7FeedCard[] } })
  | (U7EventBase & { type: "render_timeline" });

export interface U7State {
  hubCausal: boolean;
  connected: boolean;
  rewritten: boolean;
  clearFloor: number;
  hubLog: Map<string, U7FeedCard>;
  nodeLog: Map<string, U7Item>;
  inboxFeed: Set<string>;
  missedFeed: Set<string>;
  inboxItems: Set<string>;
  missedItems: Set<string>;
  received: Map<string, U7FeedCard>;
  transcript: Map<string, U7Item>;
  optimistic: Map<string, U7OptimisticBubble>;
  accepted: Set<string>;
  resolved: Set<string>;
  settled: Set<string>;
  outOfBand: U7OutOfBand[];
  defects: string[];
}

/** Positive safe integer from wire/model inputs; null for absent, zero, negative, non-integer or malformed values. */
export function u7PositiveInt(value: unknown): number | null {
  if (typeof value === "bigint") {
    return value > 0n && value <= BigInt(Number.MAX_SAFE_INTEGER) ? Number(value) : null;
  }
  if (typeof value === "number") {
    return Number.isSafeInteger(value) && value > 0 ? value : null;
  }
  if (typeof value === "string" && /^[0-9]+$/.test(value)) {
    const parsed = Number(value);
    return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null;
  }
  return null;
}

function positiveBigInt(value: U7TimeValue): bigint | null {
  if (typeof value === "bigint") return value > 0n ? value : null;
  if (typeof value === "number") {
    return Number.isFinite(value) && Number.isInteger(value) && value > 0 ? BigInt(value) : null;
  }
  if (typeof value === "string" && /^[0-9]+$/.test(value)) {
    try {
      const parsed = BigInt(value);
      return parsed > 0n ? parsed : null;
    } catch {
      return null;
    }
  }
  return null;
}

/**
 * One unified time key on the nanosecond scale. Valid positive `at_ns` wins, then `at_ms * 1_000_000` (including RFC3339
 * wire timestamps parsed at full nanosecond precision), otherwise Unknown (bucket 1, value 0) and never Epoch 0.
 */
export function u7TimeKey(entry: U7TimestampFields): { bucket: 0 | 1; valueNs: bigint } {
  const ns = positiveBigInt(entry.at_ns);
  if (ns !== null) return { bucket: 0, valueNs: ns };
  const ms = positiveBigInt(entry.at_ms);
  if (ms !== null) return { bucket: 0, valueNs: ms * U7_NS_PER_MS };
  if (typeof entry.at === "string" && entry.at) {
    const parsed = timeNs(entry.at);
    if (parsed !== null && parsed > 0n) return { bucket: 0, valueNs: parsed };
  }
  return { bucket: 1, valueNs: 0n };
}

/** Compare two timestamps on the U7 unified time key (earlier first; Unknown after known). */
export function u7CompareTime(a: U7TimestampFields & { id: string }, b: U7TimestampFields & { id: string }): number {
  const ta = u7TimeKey(a);
  const tb = u7TimeKey(b);
  if (ta.bucket !== tb.bucket) return ta.bucket - tb.bucket;
  if (ta.valueNs !== tb.valueNs) return ta.valueNs < tb.valueNs ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Positive integer causal_seq when present, otherwise the 1-based turn; the single effective causal sequence. */
export function u7EffectiveCausalSeq(entry: { causal_seq?: U7CausalValue; turn?: number | null }): number {
  const seq = u7PositiveInt(entry.causal_seq);
  if (seq !== null) return seq;
  return u7PositiveInt(entry.turn) ?? 0;
}

/** Effective causal sequence of an item or optimistic bubble (positive causal_seq, else turn). */
export function u7ItemCausalSeq(entry: { causal_seq?: U7CausalValue; turn?: number | null }): number {
  return u7EffectiveCausalSeq(entry);
}

/** Web transcript item effective causal sequence: positive causal_seq when present, else its 1-based transcript sequence. */
export function u7WebItemCausalSeq(entry: { causal_seq?: U7CausalValue; seq?: number | null }): number {
  return u7PositiveInt(entry.causal_seq) ?? u7PositiveInt(entry.seq) ?? 0;
}

/**
 * Anchor-inherited effective causal sequence for a card: the visible anchor item's effective causal sequence when its
 * `after_item_id` is visible, otherwise the card's own positive causal_seq, otherwise 0.
 */
export function u7AnchorCausalSeq(
  card: U7FeedCard,
  transcript: ReadonlyMap<string, U7Item> | readonly U7Item[],
): number {
  const anchorId = u7NonEmptyString(card.after_item_id);
  if (anchorId !== null) {
    const anchor = Array.isArray(transcript)
      ? (transcript as readonly U7Item[]).find((item) => item.id === anchorId)
      : (transcript as ReadonlyMap<string, U7Item>).get(anchorId);
    if (anchor !== undefined) return u7ItemCausalSeq(anchor);
  }
  return u7PositiveInt(card.causal_seq) ?? 0;
}

function u7NonEmptyString(value: unknown): string | null {
  return typeof value === "string" && value.length > 0 ? value : null;
}

/** Highest effective causal sequence among visible user items (>= clear floor), 0 when none. */
export function u7MaxVisibleUserCausalSeq(
  transcript: Iterable<U7Item>,
  clearFloor = 0,
): number {
  let max = 0;
  for (const item of transcript) {
    if (item.role !== "user") continue;
    const seq = u7ItemCausalSeq(item);
    if (seq >= clearFloor && seq > max) max = seq;
  }
  return max;
}

/** Effective causal sequence of a received card under the resolved/settled state (U7-PRECISION). */
export function u7CardCausalSeq(
  card: U7FeedCard,
  transcript: ReadonlyMap<string, U7Item> | readonly U7Item[],
  resolved: ReadonlySet<string>,
  settled: ReadonlySet<string>,
  clearFloor = 0,
): number {
  if (resolved.has(card.id)) return u7AnchorCausalSeq(card, transcript);
  if (settled.has(card.id)) {
    const visible = Array.isArray(transcript) ? (transcript as readonly U7Item[]) : [...(transcript as ReadonlyMap<string, U7Item>).values()];
    return u7MaxVisibleUserCausalSeq(visible, clearFloor);
  }
  return u7AnchorCausalSeq(card, transcript);
}

/** Whether a feed entry carries any optional causal anchor field (`docs/protocol/protocol.md` "Chat feed causal anchors"). */
export function u7HasCausalFields(entry: {
  turn_id?: string | null;
  after_item_id?: string | null;
  causal_seq?: U7CausalValue;
  causal_epoch?: U7CausalValue;
}): boolean {
  return u7NonEmptyString(entry.turn_id) !== null
    || u7NonEmptyString(entry.after_item_id) !== null
    || u7PositiveInt(entry.causal_seq) !== null
    || u7PositiveInt(entry.causal_epoch) !== null;
}

/**
 * Wire `clear_floor_seq` is an exclusive lower bound; the contract's inclusive minimum kept effective causal sequence
 * is `clear_floor_seq + 1` when a clear floor is active, and 0 when none is present.
 */
export function u7ClearFloorInclusive(clearFloorSeq: number | null | undefined): number {
  if (typeof clearFloorSeq !== "number" || !Number.isFinite(clearFloorSeq) || !Number.isInteger(clearFloorSeq) || clearFloorSeq < 0) {
    return 0;
  }
  return clearFloorSeq + 1;
}

function defect(state: U7State, message: string): void {
  state.defects.push(message);
}

function sortedKeys<K>(values: Iterable<K>): string[] {
  return [...values].map(String).sort();
}

function sameStringSet(a: readonly string[], b: readonly string[]): boolean {
  const left = [...a].sort();
  const right = [...b].sort();
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

/** Create the deterministic U7 convergence state, seeding and checking the optional initial snapshot. */
export function createU7State(input: { hub: U7HubInfo; initial?: U7InitialState; where?: string }): U7State {
  const initial = input.initial ?? {};
  const state: U7State = {
    hubCausal: Boolean(input.hub.causal_fields),
    connected: true,
    rewritten: false,
    clearFloor: typeof initial.clear_floor === "number" && Number.isInteger(initial.clear_floor) && initial.clear_floor >= 0 ? initial.clear_floor : 0,
    hubLog: new Map(),
    nodeLog: new Map(),
    inboxFeed: new Set(),
    missedFeed: new Set(),
    inboxItems: new Set(),
    missedItems: new Set(),
    received: new Map(),
    transcript: new Map(),
    optimistic: new Map(),
    accepted: new Set(),
    resolved: new Set(),
    settled: new Set(),
    outOfBand: initial.out_of_band ? initial.out_of_band.map((entry) => ({ ...entry })) : [],
    defects: [],
  };
  const where = input.where ?? "initial";
  for (const item of initial.transcript ?? []) {
    state.transcript.set(item.id, item);
    state.nodeLog.set(item.id, item);
  }
  for (const card of initial.feed ?? []) {
    state.received.set(card.id, card);
    state.hubLog.set(card.id, card);
  }
  for (const bubble of initial.optimistic ?? []) state.optimistic.set(bubble.id, bubble);
  for (const key of ["held", "resolved", "settled"] as const) {
    for (const cardId of initial[key] ?? []) {
      if (!state.received.has(cardId)) defect(state, `${where}: initial.${key}: ${cardId} is not in initial.feed`);
    }
  }
  for (const cardId of initial.resolved ?? []) state.resolved.add(cardId);
  for (const cardId of initial.settled ?? []) state.settled.add(cardId);
  if ([...state.resolved].some((id) => state.settled.has(id))) {
    defect(state, `${where}: initial: resolved and settled overlap`);
  }
  if (initial.held !== undefined) {
    const expectedHeld = heldU7Cards(state);
    if (!sameStringSet(initial.held, expectedHeld)) {
      defect(state, `${where}: initial.held ${JSON.stringify(sortedKeys(initial.held))} does not match received minus resolved/settled ${JSON.stringify(expectedHeld)}`);
    }
  }
  for (const item of state.transcript.values()) {
    if (u7ItemCausalSeq(item) < state.clearFloor) defect(state, `${where}: initial.transcript: ${item.id} is below clear floor ${state.clearFloor}`);
  }
  for (const bubble of state.optimistic.values()) {
    if (u7ItemCausalSeq(bubble) < state.clearFloor) defect(state, `${where}: initial.optimistic: ${bubble.id} is below clear floor ${state.clearFloor}`);
  }
  for (const card of state.received.values()) {
    if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
      defect(state, `${where}: initial.feed: ${card.id} is below clear floor ${state.clearFloor}`);
    }
  }
  return state;
}

/** Held card ids: in a causal hub, received cards that are neither anchor-resolved nor settled; none on a legacy hub. */
export function heldU7Cards(state: U7State): string[] {
  if (!state.hubCausal) return [];
  return [...state.received.keys()].filter((id) => !state.resolved.has(id) && !state.settled.has(id)).sort();
}

function pruneAcceptedEchoes(state: U7State): void {
  const active = new Set([...state.optimistic.values()].map((bubble) => bubble.echo_of));
  for (const id of [...state.accepted]) if (!active.has(id)) state.accepted.delete(id);
}

/** Apply one contract event to the state, mirroring the shared cross-client U7 reference model. */
export function applyU7Event(state: U7State, event: U7Event, where: string = event.type): U7State {
  switch (event.type) {
    case "hub_emits_feed": {
      const card = event.card;
      if (state.hubLog.has(card.id) || state.received.has(card.id) || state.inboxFeed.has(card.id)) {
        defect(state, `${where}: duplicate hub feed emission ${card.id}`);
        return state;
      }
      if (state.missedFeed.has(card.id)) {
        defect(state, `${where}: duplicate hub feed emission ${card.id}`);
        return state;
      }
      state.hubLog.set(card.id, card);
      (state.connected ? state.inboxFeed : state.missedFeed).add(card.id);
      return state;
    }
    case "node_emits_user_item":
    case "node_emits_assistant_item": {
      const item = event.item;
      const expectedRole = event.type === "node_emits_user_item" ? "user" : "assistant";
      if (item.role !== expectedRole) {
        defect(state, `${where}: ${event.type} item ${item.id} has role ${item.role}`);
        return state;
      }
      if (state.nodeLog.has(item.id) || state.transcript.has(item.id) || state.inboxItems.has(item.id)) {
        defect(state, `${where}: duplicate node item emission ${item.id}`);
        return state;
      }
      if (state.missedItems.has(item.id)) {
        defect(state, `${where}: duplicate node item emission ${item.id}`);
        return state;
      }
      state.nodeLog.set(item.id, item);
      (state.connected ? state.inboxItems : state.missedItems).add(item.id);
      return state;
    }
    case "deliver_ws_feed": {
      const cardId = event.id;
      if (state.inboxFeed.has(cardId)) {
        state.inboxFeed.delete(cardId);
      } else if (state.received.has(cardId)) {
        return state;
      } else {
        defect(state, `${where}: deliver_ws_feed ${cardId} is not in flight or received`);
        return state;
      }
      const card = state.hubLog.get(cardId) ?? state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: deliver_ws_feed ${cardId} has no card record`);
        return state;
      }
      if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) return state;
      if (!state.received.has(cardId)) state.received.set(cardId, card);
      return state;
    }
    case "deliver_ws_item": {
      const itemId = event.id;
      if (state.inboxItems.has(itemId)) {
        state.inboxItems.delete(itemId);
      } else if (state.transcript.has(itemId)) {
        return state;
      } else {
        defect(state, `${where}: deliver_ws_item ${itemId} is not in flight or visible`);
        return state;
      }
      const item = state.nodeLog.get(itemId) ?? state.transcript.get(itemId);
      if (item === undefined) {
        defect(state, `${where}: deliver_ws_item ${itemId} has no item record`);
        return state;
      }
      if (u7ItemCausalSeq(item) < state.clearFloor) return state;
      if (!state.transcript.has(itemId)) state.transcript.set(itemId, item);
      return state;
    }
    case "disconnect": {
      if (!state.connected) defect(state, `${where}: disconnect while already disconnected`);
      state.connected = false;
      return state;
    }
    case "reconnect": {
      if (state.connected) defect(state, `${where}: reconnect while already connected`);
      state.connected = true;
      return state;
    }
    case "catch_up_feed": {
      if (!state.connected) {
        defect(state, `${where}: catch_up_feed while disconnected`);
        return state;
      }
      const ids = [...event.ids];
      if (!sameStringSet(ids, sortedKeys(state.hubLog.keys()))) {
        defect(state, `${where}: non-resume catch_up_feed ids ${JSON.stringify([...ids].sort())} != hub log ${JSON.stringify(sortedKeys(state.hubLog.keys()))}`);
      }
      for (const cardId of ids) {
        const card = state.hubLog.get(cardId);
        if (card === undefined) {
          defect(state, `${where}: catch_up_feed unknown card ${cardId}`);
          continue;
        }
        state.missedFeed.delete(cardId);
        if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) continue;
        if (!state.received.has(cardId)) state.received.set(cardId, card);
      }
      return state;
    }
    case "catch_up_items": {
      if (!state.connected) {
        defect(state, `${where}: catch_up_items while disconnected`);
        return state;
      }
      const ids = [...event.ids];
      if (!sameStringSet(ids, sortedKeys(state.nodeLog.keys()))) {
        defect(state, `${where}: non-resume catch_up_items ids ${JSON.stringify([...ids].sort())} != node log ${JSON.stringify(sortedKeys(state.nodeLog.keys()))}`);
      }
      for (const itemId of ids) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined) {
          defect(state, `${where}: catch_up_items unknown item ${itemId}`);
          continue;
        }
        state.missedItems.delete(itemId);
        if (u7ItemCausalSeq(item) < state.clearFloor) continue;
        if (!state.transcript.has(itemId)) state.transcript.set(itemId, item);
      }
      return state;
    }
    case "prepend_transcript_page": {
      for (const item of event.items) {
        if (u7ItemCausalSeq(item) < state.clearFloor) continue;
        if (!state.transcript.has(item.id)) state.transcript.set(item.id, item);
      }
      return state;
    }
    case "prepend_feed_page": {
      for (const card of event.cards) {
        if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) continue;
        if (!state.received.has(card.id)) state.received.set(card.id, card);
      }
      return state;
    }
    case "deliver_optimistic_bubble": {
      const bubble = event.bubble;
      if (state.optimistic.has(bubble.id) || state.transcript.has(bubble.echo_of)) {
        defect(state, `${where}: duplicate or already-echoed optimistic bubble ${bubble.id}`);
        return state;
      }
      if (u7ItemCausalSeq(bubble) < state.clearFloor) return state;
      state.optimistic.set(bubble.id, bubble);
      return state;
    }
    case "user_send_accepted": {
      const matches = [...state.optimistic.values()].filter((bubble) => bubble.echo_of === event.id);
      if (matches.length === 0) {
        defect(state, `${where}: user_send_accepted ${event.id} has no optimistic bubble`);
        return state;
      }
      state.accepted.add(event.id);
      return state;
    }
    case "echo_user_item": {
      const item = event.item;
      if (item.role !== "user") {
        defect(state, `${where}: echo_user_item ${item.id} is not a user item`);
        return state;
      }
      if (!state.accepted.has(item.id)) defect(state, `${where}: echo_user_item ${item.id} arrived before user_send_accepted`);
      for (const bubbleId of [...state.optimistic.keys()]) {
        if (state.optimistic.get(bubbleId)?.echo_of === item.id) state.optimistic.delete(bubbleId);
      }
      state.accepted.delete(item.id);
      if (u7ItemCausalSeq(item) >= state.clearFloor && !state.transcript.has(item.id)) state.transcript.set(item.id, item);
      return state;
    }
    case "resolve_anchor": {
      const cardId = event.id;
      const card = state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: resolve_anchor ${cardId} is not received`);
        return state;
      }
      if (!state.hubCausal) {
        defect(state, `${where}: resolve_anchor ${cardId} on a legacy hub without causal fields`);
        return state;
      }
      const anchorId = u7NonEmptyString(card.after_item_id);
      if (anchorId === null || !state.transcript.has(anchorId)) {
        defect(state, `${where}: resolve_anchor ${cardId} anchor ${anchorId === null ? "null" : `'${anchorId}'`} is not visible`);
        return state;
      }
      if (state.settled.has(cardId)) {
        defect(state, `${where}: resolve_anchor ${cardId} already settled`);
        return state;
      }
      state.resolved.add(cardId);
      return state;
    }
    case "settle_fallback": {
      const cardId = event.id;
      const card = state.received.get(cardId);
      if (card === undefined) {
        defect(state, `${where}: settle_fallback ${cardId} is not received`);
        return state;
      }
      if (state.resolved.has(cardId)) {
        defect(state, `${where}: settle_fallback ${cardId} already resolved`);
        return state;
      }
      state.settled.add(cardId);
      return state;
    }
    case "clear_floor": {
      const seq = event.seq;
      if (seq <= state.clearFloor) defect(state, `${where}: clear_floor seq ${seq} does not advance ${state.clearFloor}`);
      state.clearFloor = Math.max(state.clearFloor, seq);
      const floor = state.clearFloor;
      const dropCards = [...state.received.keys()].filter((cardId) => {
        const card = state.received.get(cardId)!;
        return u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) < floor;
      });
      // Evaluate every effective causal sequence before mutating transcript/optimistic so anchored cards inherit
      // their visible anchor's effective causal sequence and settled fallback uses the pre-clip user set.
      const keepInboxFeed = new Set([...state.inboxFeed].filter((cardId) => {
        const card = state.hubLog.get(cardId);
        return card !== undefined && u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) >= floor;
      }));
      const keepMissedFeed = new Set([...state.missedFeed].filter((cardId) => {
        const card = state.hubLog.get(cardId);
        return card !== undefined && u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, floor) >= floor;
      }));
      const keepInboxItems = new Set([...state.inboxItems].filter((itemId) => {
        const item = state.nodeLog.get(itemId);
        return item !== undefined && u7ItemCausalSeq(item) >= floor;
      }));
      const keepMissedItems = new Set([...state.missedItems].filter((itemId) => {
        const item = state.nodeLog.get(itemId);
        return item !== undefined && u7ItemCausalSeq(item) >= floor;
      }));
      for (const cardId of dropCards) {
        state.received.delete(cardId);
        state.resolved.delete(cardId);
        state.settled.delete(cardId);
      }
      for (const [itemId, item] of [...state.transcript]) {
        if (u7ItemCausalSeq(item) < floor) state.transcript.delete(itemId);
      }
      for (const [bubbleId, bubble] of [...state.optimistic]) {
        if (u7ItemCausalSeq(bubble) < floor) state.optimistic.delete(bubbleId);
      }
      pruneAcceptedEchoes(state);
      state.inboxFeed = keepInboxFeed;
      state.missedFeed = keepMissedFeed;
      state.inboxItems = keepInboxItems;
      state.missedItems = keepMissedItems;
      return state;
    }
    case "branch_rewind": {
      const toTurn = event.to_turn;
      state.rewritten = true;
      const removedItems = new Set([...state.transcript.values()].filter((item) => u7ItemCausalSeq(item) > toTurn).map((item) => item.id));
      const removedLogItems = new Set([...state.nodeLog.values()].filter((item) => u7ItemCausalSeq(item) > toTurn).map((item) => item.id));
      const retractedItems = new Set([...removedItems, ...removedLogItems]);
      const removedCards = new Set<string>();
      for (const source of [state.received, state.hubLog]) {
        for (const card of source.values()) {
          const anchorId = u7NonEmptyString(card.after_item_id);
          const causal = u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor);
          if (causal > toTurn || (anchorId !== null && retractedItems.has(anchorId))) removedCards.add(card.id);
        }
      }
      for (const [itemId, item] of [...state.transcript]) {
        if (retractedItems.has(itemId) || u7ItemCausalSeq(item) > toTurn) state.transcript.delete(itemId);
      }
      for (const [itemId, item] of [...state.nodeLog]) {
        if (retractedItems.has(itemId) || u7ItemCausalSeq(item) > toTurn) state.nodeLog.delete(itemId);
      }
      for (const [bubbleId, bubble] of [...state.optimistic]) {
        if (u7ItemCausalSeq(bubble) > toTurn) state.optimistic.delete(bubbleId);
      }
      pruneAcceptedEchoes(state);
      for (const cardId of removedCards) state.received.delete(cardId);
      for (const cardId of [...state.resolved]) {
        if (removedCards.has(cardId) || !state.received.has(cardId)) state.resolved.delete(cardId);
      }
      for (const cardId of [...state.settled]) {
        if (removedCards.has(cardId) || !state.received.has(cardId)) state.settled.delete(cardId);
      }
      for (const cardId of removedCards) state.hubLog.delete(cardId);
      for (const cardId of [...state.inboxFeed]) {
        const card = state.hubLog.get(cardId);
        if (card === undefined || u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) > toTurn) state.inboxFeed.delete(cardId);
      }
      for (const cardId of [...state.missedFeed]) {
        const card = state.hubLog.get(cardId);
        if (card === undefined || u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) > toTurn) state.missedFeed.delete(cardId);
      }
      for (const itemId of [...state.inboxItems]) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined || u7ItemCausalSeq(item) > toTurn) state.inboxItems.delete(itemId);
      }
      for (const itemId of [...state.missedItems]) {
        const item = state.nodeLog.get(itemId);
        if (item === undefined || u7ItemCausalSeq(item) > toTurn) state.missedItems.delete(itemId);
      }
      for (const item of event.replacement.items) {
        state.nodeLog.set(item.id, item);
        if (u7ItemCausalSeq(item) >= state.clearFloor) state.transcript.set(item.id, item);
        else state.transcript.delete(item.id);
      }
      for (const card of event.replacement.cards) {
        state.resolved.delete(card.id);
        state.settled.delete(card.id);
        state.hubLog.set(card.id, card);
        if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
          state.received.delete(card.id);
          continue;
        }
        state.received.set(card.id, card);
        const anchorId = u7NonEmptyString(card.after_item_id);
        if (state.hubCausal && anchorId !== null && state.transcript.has(anchorId)) state.resolved.add(card.id);
      }
      return state;
    }
    case "render_timeline":
      return state;
    default:
      defect(state, `${where}: unknown event type`);
      return state;
  }
}

export interface U7ProjectedEntry extends U7TimestampFields {
  id: string;
  role: "user" | "assistant" | "optimistic";
  turn?: number | null;
  causal_seq?: U7CausalValue;
  /** Other transcript item ids covered by this entry (for example a Web exchange segment), mapped to their effective causal sequence. */
  anchors?: Readonly<Record<string, number>>;
}

export interface U7ProjectedCard extends U7FeedCard {
  id: string;
}

export interface U7ProjectInput {
  hubCausal: boolean;
  transcript: readonly U7ProjectedEntry[];
  cards: readonly U7ProjectedCard[];
  optimistic?: readonly U7OptimisticBubble[];
  clearFloor?: number;
  resolved?: ReadonlySet<string>;
  settled?: ReadonlySet<string>;
}

export interface U7ProjectResult {
  order: string[];
  held: string[];
  clipped: string[];
  effectiveCausalSeq: Map<string, number>;
}

interface U7OrderCandidate extends U7TimestampFields {
  id: string;
  roleRank: 0 | 1 | 2;
  causalSeq: number;
}

/** Build the item-id to transcript-entry anchor index with each anchor item's effective causal sequence. */
export function u7BuildAnchorIndex(entries: readonly U7ProjectedEntry[]): Map<string, { entryId: string; causalSeq: number }> {
  const index = new Map<string, { entryId: string; causalSeq: number }>();
  for (const entry of entries) {
    const entrySeq = u7EffectiveCausalSeq(entry);
    if (!index.has(entry.id)) index.set(entry.id, { entryId: entry.id, causalSeq: entrySeq });
    if (entry.anchors) {
      for (const [itemId, causalSeq] of Object.entries(entry.anchors)) {
        if (!index.has(itemId)) index.set(itemId, { entryId: entry.id, causalSeq });
      }
    }
  }
  return index;
}

function compareCausal(a: U7OrderCandidate, b: U7OrderCandidate): number {
  if (a.causalSeq !== b.causalSeq) return a.causalSeq - b.causalSeq;
  if (a.roleRank !== b.roleRank) return a.roleRank - b.roleRank;
  return u7CompareTime(a, b);
}

function compareWallClock(a: U7OrderCandidate, b: U7OrderCandidate): number {
  return u7CompareTime(a, b);
}

/** Single U7 ordering key comparator: causal tuple in a causal hub, unified time key for legacy hubs. */
export function u7CompareEntries(
  a: U7OrderCandidate,
  b: U7OrderCandidate,
  hubCausal: boolean,
): number {
  return hubCausal ? compareCausal(a, b) : compareWallClock(a, b);
}

/** Project the visible inline timeline ids for the given transcript, feed cards and optimistic bubbles. */
export function u7ProjectEntries(input: U7ProjectInput): U7ProjectResult {
  const clearFloor = input.clearFloor ?? 0;
  const visibleTranscript = input.transcript.filter((entry) => u7EffectiveCausalSeq(entry) >= clearFloor);
  const anchors = u7BuildAnchorIndex(visibleTranscript);
  const maxUserSeq = (): number => {
    let max = 0;
    for (const entry of input.transcript) {
      if (entry.role !== "user") continue;
      const seq = u7EffectiveCausalSeq(entry);
      if (seq >= clearFloor && seq > max) max = seq;
    }
    return max;
  };
  const resolved = new Set(input.resolved ?? []);
  const settled = new Set(input.settled ?? []);
  const candidates: U7OrderCandidate[] = [];
  const effectiveCausalSeq = new Map<string, number>();
  const clipped: string[] = [];

  for (const entry of input.transcript) {
    const causal = u7EffectiveCausalSeq(entry);
    if (causal < clearFloor) {
      clipped.push(entry.id);
      continue;
    }
    effectiveCausalSeq.set(entry.id, causal);
    candidates.push({
      id: entry.id,
      roleRank: entry.role === "user" ? 0 : 1,
      causalSeq: causal,
      at_ns: entry.at_ns,
      at_ms: entry.at_ms,
      at: entry.at,
    });
  }
  for (const bubble of input.optimistic ?? []) {
    const causal = u7EffectiveCausalSeq(bubble);
    if (causal < clearFloor) {
      clipped.push(bubble.id);
      continue;
    }
    effectiveCausalSeq.set(bubble.id, causal);
    candidates.push({
      id: bubble.id,
      roleRank: 0,
      causalSeq: causal,
      at_ns: bubble.at_ns,
      at_ms: bubble.at_ms,
      at: bubble.at,
    });
  }

  const cardById = new Map(input.cards.map((card) => [card.id, card]));
  const anchorSeqFor = (card: U7FeedCard): number => {
    const anchorId = u7NonEmptyString(card.after_item_id);
    if (anchorId !== null) {
      const target = anchors.get(anchorId);
      if (target !== undefined) return target.causalSeq;
    }
    return u7PositiveInt(card.causal_seq) ?? 0;
  };
  if (input.hubCausal) {
    for (const cardId of [...resolved].sort()) {
      const card = cardById.get(cardId);
      if (card === undefined) continue;
      const causal = anchorSeqFor(card);
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 2, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
    const maxUser = maxUserSeq();
    for (const cardId of [...settled].sort()) {
      const card = cardById.get(cardId);
      if (card === undefined) continue;
      const causal = resolved.has(cardId) ? anchorSeqFor(card) : maxUser;
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 2, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
  } else {
    for (const cardId of [...cardById.keys()].sort()) {
      const card = cardById.get(cardId)!;
      const causal = anchorSeqFor(card);
      effectiveCausalSeq.set(cardId, causal);
      if (causal < clearFloor) {
        clipped.push(cardId);
        continue;
      }
      candidates.push({ id: cardId, roleRank: 0, causalSeq: causal, at_ns: card.at_ns, at_ms: card.at_ms, at: card.at });
    }
  }

  candidates.sort((a, b) => u7CompareEntries(a, b, input.hubCausal));
  const order = candidates.map((entry) => entry.id);
  const held = input.hubCausal
    ? [...cardById.keys()].filter((id) => !resolved.has(id) && !settled.has(id)).sort()
    : [];
  return { order, held, clipped, effectiveCausalSeq };
}

/** Render the inline timeline ids in single causal (or legacy wall-clock) order. */
export function renderU7Timeline(state: U7State): string[] {
  const transcript: U7ProjectedEntry[] = [...state.transcript.values()].map((item) => ({
    id: item.id,
    role: item.role,
    turn: item.turn,
    causal_seq: item.causal_seq,
    at_ns: item.at_ns,
    at_ms: item.at_ms,
    at: item.at,
    anchors: { [item.id]: u7ItemCausalSeq(item) },
  }));
  const cards: U7ProjectedCard[] = [...state.received.values()];
  return u7ProjectEntries({
    hubCausal: state.hubCausal,
    transcript,
    cards,
    optimistic: [...state.optimistic.values()],
    clearFloor: state.clearFloor,
    resolved: state.resolved,
    settled: state.settled,
  }).order;
}

/**
 * State invariants from the shared U7 contract, used by property runs and diagnostics. `placedAfter` tracks resolved
 * card/anchor placements that may not regress before an authoritative rewrite.
 */
export function u7CheckInvariants(
  state: U7State,
  renderedIds: readonly string[],
  placedAfter: Set<[string, string]> = new Set(),
): string[] {
  const errors: string[] = [];
  for (const cardId of state.resolved) {
    if (state.settled.has(cardId)) errors.push(`resolved and settled overlap: ${cardId}`);
  }
  if (new Set(renderedIds).size !== renderedIds.length) errors.push(`duplicate inline ids in ${JSON.stringify(renderedIds)}`);
  const index = new Map(renderedIds.map((id, position) => [id, position]));
  for (const bubble of state.optimistic.values()) {
    if (index.has(bubble.id) && index.has(bubble.echo_of)) errors.push(`optimistic bubble ${bubble.id} rendered with echo ${bubble.echo_of}`);
  }
  const activeEchoes = new Set([...state.optimistic.values()].map((bubble) => bubble.echo_of));
  for (const echo of state.accepted) {
    if (!activeEchoes.has(echo)) errors.push(`accepted optimistic sends without an active bubble: ${echo}`);
  }
  for (const cardId of state.resolved) {
    const card = state.received.get(cardId);
    if (card === undefined) {
      errors.push(`resolved card ${cardId} is not received`);
      continue;
    }
    const anchorId = u7NonEmptyString(card.after_item_id);
    if (anchorId === null || !state.transcript.has(anchorId)) {
      errors.push(`resolved card ${cardId} has no visible anchor ${anchorId === null ? "null" : anchorId}`);
      continue;
    }
    const cardPos = index.get(cardId);
    const anchorPos = index.get(anchorId);
    if (cardPos === undefined || anchorPos === undefined) {
      errors.push(`resolved card ${cardId} or anchor ${anchorId} is not rendered`);
      continue;
    }
    if (anchorPos > cardPos) errors.push(`resolved card ${cardId} sorts before its anchor ${anchorId}`);
    const anchorSeq = u7ItemCausalSeq(state.transcript.get(anchorId)!);
    const nextUsers = [...state.transcript.values()]
      .filter((item) => item.role === "user" && u7ItemCausalSeq(item) > anchorSeq && index.has(item.id))
      .sort((a, b) => u7ItemCausalSeq(a) - u7ItemCausalSeq(b) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    const next = nextUsers[0];
    if (next && cardPos > index.get(next.id)!) errors.push(`resolved card ${cardId} sorts after next user ${next.id}`);
  }
  for (const cardId of state.settled) {
    if (!state.received.has(cardId)) {
      errors.push(`settled card ${cardId} is not received`);
      continue;
    }
    const cardPos = index.get(cardId);
    if (cardPos === undefined) {
      errors.push(`settled card ${cardId} is not rendered`);
      continue;
    }
    for (const item of state.transcript.values()) {
      if (item.role === "user" && u7ItemCausalSeq(item) >= state.clearFloor && index.has(item.id) && index.get(item.id)! > cardPos) {
        errors.push(`settled fallback ${cardId} sorts before known user ${item.id}`);
      }
    }
  }
  if (!state.rewritten) {
    for (const [cardId, anchorId] of placedAfter) {
      if (index.has(cardId) && index.has(anchorId) && index.get(anchorId)! > index.get(cardId)!) {
        errors.push(`card ${cardId} jumped before ${anchorId} without a rewrite`);
      }
    }
  }
  for (const entryId of renderedIds) {
    const item = state.transcript.get(entryId);
    const bubble = state.optimistic.get(entryId);
    const card = state.received.get(entryId);
    const record = item ?? bubble ?? card;
    if (record === undefined) {
      errors.push(`rendered entry ${entryId} has no source record`);
      continue;
    }
    const seq = item !== undefined || bubble !== undefined
      ? u7ItemCausalSeq(record)
      : u7CardCausalSeq(card!, state.transcript, state.resolved, state.settled, state.clearFloor);
    if (seq < state.clearFloor) errors.push(`rendered entry ${entryId} is below clear floor ${state.clearFloor}`);
  }
  for (const card of state.received.values()) {
    if (u7CardCausalSeq(card, state.transcript, state.resolved, state.settled, state.clearFloor) < state.clearFloor) {
      errors.push(`received card ${card.id} is below clear floor ${state.clearFloor}`);
    }
  }
  for (const item of state.transcript.values()) {
    if (u7ItemCausalSeq(item) < state.clearFloor) errors.push(`visible item ${item.id} is below clear floor ${state.clearFloor}`);
  }
  for (const bubble of state.optimistic.values()) {
    if (u7ItemCausalSeq(bubble) < state.clearFloor) errors.push(`optimistic bubble ${bubble.id} is below clear floor ${state.clearFloor}`);
  }
  for (const cardId of state.resolved) {
    const card = state.received.get(cardId);
    const anchorId = card ? u7NonEmptyString(card.after_item_id) : null;
    if (anchorId !== null && index.has(anchorId) && index.has(cardId) && index.get(anchorId)! < index.get(cardId)!) {
      placedAfter.add([cardId, anchorId]);
    }
  }
  return errors;
}
