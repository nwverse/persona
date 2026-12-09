// Where the chat marks that the replies' model changed (#5034, cindy's model-only switch divider): between two visible
// replies whose models are both known and differ. Only what the transcript says wrote a reply counts (Item.model), never
// the model picker; a reply whose model is unknown is skipped, and nothing goes inside an exchange.

import { legacyEngineSwitch } from "./engine-switch";
import { cleanModelRef, modelDisplayName, sameModelId } from "./model-display";
import { isOrchestratorModelId } from "./orchestrator-models";
import type { ChatLine, ChatLinesOptions, Segment } from "./turns";
import type { Item } from "./types";

/** The model the replies were written by before an exchange (`from`) and in it (`to`), as the transcript names them.
 *  `refusal`: the switch was an upstream refusal's fallback (#23233), the refusal record's category with it. */
export interface ModelChange {
  from: string;
  to: string;
  refusal?: { category?: string };
}

/** A model id without what only says where it runs or which snapshot it is, its case kept: a gateway's vendor path
 *  ("vendor/glm-5.1"), Bedrock's region and vendor prefix and version suffix ("us.anthropic.…-v1:0"), Vertex's
 *  "@<date>", a trailing "-YYYYMMDD". A context-size suffix ("[1m]") stays: it names another model to compare with. */
export function bareModel(id: string): string {
  let s = id.trim();
  s = s.slice(s.lastIndexOf("/") + 1);
  s = s.replace(/^(?:[a-z]+\.)?anthropic\./i, "");
  s = s.replace(/@[^@]*$/, "");
  s = s.replace(/-v\d+:\d+(?=(?:\[[^\]]*\])?$)/i, ""); // only with the colon: "deepseek-v3" is a model
  s = s.replace(/-\d{8}(?=(?:\[[^\]]*\])?$)/, "");
  return s || id.trim();
}

/** A model id as the chat names it, its name for people (#26534, lib/model-display.ts): "claude-sonnet-4-5-20250929" →
 *  "Sonnet 4.5", "model_api/seed-lite-20261124-1" → "Seed Lite". The id itself is the reply's model detail. */
export function replyModelName(id: string): string {
  return modelIdentity(id).name;
}

/** What the chat compares and shows of a model id: the same id written another way (an alias, a pinned snapshot,
 *  Bedrock's or Vertex's form, another case) has the same `canonical`. */
export interface ModelIdentity {
  canonical: string;
  name: string;
}

// Every push builds the chat's lines again and asks this of each exchange's model: a few ids, asked over and over.
const IDENTITIES = new Map<string, ModelIdentity>();
const MAX_IDENTITIES = 256;

export function modelIdentity(id: string): ModelIdentity {
  const known = IDENTITIES.get(id);
  if (known) return known;
  const bare = bareModel(id);
  const identity = { canonical: bare.toLowerCase(), name: modelDisplayName(id) || bare };
  if (IDENTITIES.size >= MAX_IDENTITIES) IDENTITIES.delete(IDENTITIES.keys().next().value!);
  IDENTITIES.set(id, identity);
  return identity;
}

function later(a: Item, b: Item): boolean {
  if (a.seq !== b.seq) return a.seq > b.seq;
  return Number(a.id.split("#")[1] ?? 0) > Number(b.id.split("#")[1] ?? 0);
}

/** The model that wrote an exchange's reply: that of its latest assistant item that names one, its answer and every
 *  step alike (a tool call included), so work a fallback model did after the last words counts. */
export function replyModel(seg: Segment): string | undefined {
  let latest: Item | undefined;
  const see = (it: Item | undefined) => {
    if (it?.role === "assistant" && it.model && (!latest || later(it, latest))) latest = it;
  };
  see(seg.answer);
  for (const st of seg.steps) see(st.kind === "tool" ? st.use : st.item);
  return latest?.model;
}

/** The switch an upstream refusal's fallback record names (#2528): the model it moved to; undefined for any other
 *  notice, a refusal without a fallback, or one whose fallback model is not recorded. */
function refusalSwitch(item: Item): { to: string; category?: string } | undefined {
  const r = item.model_refusal;
  return r?.subtype === "model_refusal_fallback" && r.fallback_model ? { to: r.fallback_model, category: r.category } : undefined;
}

const sameModel = (a: ModelIdentity, b: ModelIdentity) => a.canonical === b.canonical || a.name === b.name;

/** `lines` with each visible exchange whose reply's model differs from the previous visible reply's marked
 *  (Segment.modelChange). The same model written another way is no change (modelIdentity), nor are two ids the chat
 *  names alike. A folded round (supervision, background) is no visible reply; an exchange whose model is unknown
 *  neither gets a mark nor ends the run. The first exchange on another engine (Segment.engineSwitch, #5054) gets none:
 *  its switch divider names the model already; the next exchange is compared with it.
 *  An upstream refusal's fallback notice after an exchange whose divider names the same switch puts its reason on that
 *  divider (`refusal`) and is marked `onDivider`, so the chat says the switch once (#23233, #24276); one with no
 *  such divider is the switch's mark itself, so the next reply on its model gets none. */
export function markModelChanges(lines: ChatLine[], collaborationRoles = true): ChatLine[] {
  let previous: { id: string; identity: ModelIdentity } | undefined;
  let lastSegment = -1;
  const out: ChatLine[] = [];
  for (const line of lines) {
    if (line.kind === "notice") {
      const refused = refusalSwitch(line.item);
      if (refused) {
        const to = modelIdentity(refused.to);
        const seg = out[lastSegment];
        const change = seg?.kind === "segment" ? seg.seg.modelChange : undefined;
        if (seg?.kind === "segment" && change && sameModel(modelIdentity(change.to), to)) {
          out[lastSegment] = { ...seg, seg: { ...seg.seg, modelChange: { ...change, refusal: { category: refused.category } } } };
          out.push({ ...line, onDivider: true });
          continue;
        }
        previous = { id: refused.to, identity: to };
      }
      out.push(line);
      continue;
    }
    if (line.kind !== "segment") {
      out.push(line);
      continue;
    }
    const model = replyModel(line.seg);
    if (model) {
      const from = previous;
      const identity = modelIdentity(model);
      previous = { id: model, identity };
      const sw = collaborationRoles ? line.seg.engineSwitch : legacyEngineSwitch(line.seg.engineSwitch);
      if (from && !sw && !sameModel(from.identity, identity)) {
        out.push({ ...line, seg: { ...line.seg, modelChange: { from: from.id, to: model } } });
        lastSegment = out.length - 1;
        continue;
      }
    }
    out.push(line);
    lastSegment = out.length - 1;
  }
  return out;
}

/** What an exchange's footer says of the model that wrote its reply (#26534, docs/web/web.md "Model names"): `answered`
 *  the id the transcript reports (the real upstream name, shown with the reply's model detail); `picked` the id that was
 *  asked for then, where known; `switched` the model a switch just before the exchange went to; `off` the model
 *  differs from the pick and this reply shows the warning. A quiet repeat still carries both IDs. */
export interface ReplyModel {
  answered: string;
  picked?: string;
  switched?: string;
  off?: boolean;
}

/** The model a switch's notice went to (Item.model_switch, #26534); undefined for any other item. */
const switchOf = (item: Item | undefined): string | undefined =>
  item?.role === "system" && item.kind === "notice" && typeof item.model_switch === "string" ? item.model_switch : undefined;

/** `lines` with each visible exchange's reply model (Segment.replyModel). Which model was picked for a reply is known
 *  after a switch (its notice names it) and, for the replies since the model last changed, from `asked`: the model the
 *  conversation was last asked to run (Session.requested_model, never the pick for the next message). Before a change
 *  nothing explains (a launcher restarted, an older switch) it is unknown, and the footer names the model without
 *  comparing. While the latest exchange has no reply yet, `asked` may already be the next one's: nothing is compared
 *  with it then. A switch's notice draws nothing of its own (`onDivider`): the next reply says it.
 *  Inside a known Orchestrator era, warn once for adjacent replies with the same reported model ID, unless there is
 *  an explicit fallback. This presentation rule does not attribute the reply to a routing role. */
export function markReplyModels(
  lines: ChatLine[],
  { asked, replyModelAgent, activeModelFallback }: Pick<ChatLinesOptions, "asked" | "replyModelAgent" | "activeModelFallback"> = {},
): ChatLine[] {
  const out = lines.slice();
  const eras: { pick?: string; marked: boolean; agent?: string }[] = [{ marked: false }];
  const marks: { at: number; answered: string; switched?: string; era: number; fallback: boolean }[] = [];
  let agent: string | undefined;
  let latestEngineStart = 0;
  let pending: string | undefined;
  let previous: string | undefined;
  let fallbackTo: string | undefined;
  let latestAnswered = false;
  out.forEach((line, i) => {
    if (line.kind === "notice") {
      const switched = switchOf(line.item);
      if (switched !== undefined) {
        pending = switched;
        fallbackTo = undefined;
        out[i] = { ...line, onDivider: true };
      }
      const refused = refusalSwitch(line.item);
      if (refused) {
        // The transcript places this notice after its exchange, including when the answering model stayed the same.
        const lastReply = marks.at(-1);
        if (latestAnswered && lastReply && sameModelId(lastReply.answered, refused.to)) lastReply.fallback = true;
        if (line.item.model_refusal?.scope === "session") fallbackTo = refused.to;
      }
      return;
    }
    if (line.kind !== "segment") return;
    if (line.seg.engineSwitch) {
      agent = line.seg.engineSwitch.to;
      latestEngineStart = eras.length;
      eras.push({ marked: false, agent });
      pending = undefined;
      previous = undefined;
      fallbackTo = undefined;
    }
    const answered = replyModel(line.seg);
    latestAnswered = Boolean(answered);
    if (answered) {
      let to: string | undefined;
      if (pending !== undefined) {
        to = pending || undefined;
        eras.push({ pick: to, marked: true, agent });
        pending = undefined;
      } else if (previous && !sameModelId(previous, answered) && modelIdentity(previous).canonical !== modelIdentity(answered).canonical) {
        eras.push({ marked: false, agent });
      }
      if (fallbackTo && !sameModelId(fallbackTo, answered)) fallbackTo = undefined;
      marks.push({ at: i, answered, switched: to, era: eras.length - 1, fallback: Boolean(fallbackTo) });
      previous = answered;
    }
    // a switch inside the exchange's own work applies from the next one
    for (const st of line.seg.steps) {
      const inner = st.kind === "notice" ? switchOf(st.item) : undefined;
      if (inner !== undefined) {
        pending = inner;
        fallbackTo = undefined;
      }
    }
  });
  const last = eras[eras.length - 1];
  if (asked && latestAnswered && pending === undefined && !last.marked) last.pick = asked;
  for (const [i, m] of marks.entries()) {
    const line = out[m.at];
    if (line.kind !== "segment") continue;
    const era = eras[m.era];
    const pick = era.pick;
    const rm: ReplyModel = { answered: m.answered };
    if (pick) rm.picked = pick;
    if (m.switched) rm.switched = m.switched;
    if (pick && !sameModelId(pick, m.answered)) {
      const prior = marks[i - 1];
      const priorLine = out[m.at - 1];
      const engine = (m.era >= latestEngineStart ? replyModelAgent : undefined) ?? era.agent;
      const repeated = engine === "agy" && isOrchestratorModelId(cleanModelRef(pick)) && !m.fallback &&
        !(activeModelFallback && era === last) && !line.seg.cut && priorLine?.kind === "segment" && !priorLine.seg.cut &&
        prior?.at === m.at - 1 && prior.era === m.era && prior.answered === m.answered;
      if (!repeated) rm.off = true;
    }
    out[m.at] = { ...line, seg: { ...line.seg, replyModel: rm } };
  }
  return out;
}
