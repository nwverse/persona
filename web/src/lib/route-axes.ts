// The four independent dimensions of a pick (four-dimension model picker): engine (the runtime that runs the agent), channel
// (where its model is served: the runtime's own sign-in, a managed gateway such as a Persona-managed provider, a
// computer's own launcher), model and thinking effort. The hub's launchers and picker providers each stand for one
// engine × channel pair; this splits them so the engine column only ever lists real runtimes and every gateway,
// managed launcher or computer launcher lands in the channel column.
//
// Pure and catalog-free on purpose: it works from what every picker already has (a provider's explicit runtime and
// channel when the hub declared them, else its engine and name), so the chat, New Agent, Settings presets and task
// fields share one rule. Compatibility is the pairs that exist: a channel the chosen engine has no launcher on is
// offered greyed with why, never hidden and never pickable.
import { t } from "../i18n";
import { agentId, agentName } from "./agent-kind";
import { runtimeLabel } from "./execution";

/** One launcher or picker provider, as much of it as the axes need. */
export interface AxisSource {
  id: string;
  name: string;
  /** The engine it runs (AgentMark id or raw agent string). */
  engine?: string;
  /** Hub-declared dimensions (execution catalog routes). */
  runtime?: string;
  channel?: string;
  /** Why it can't be picked here (a failed check, out of scope): carried to its channel option. */
  unavailable?: string;
  unavailableUntil?: string;
}

/** Native channel id shared by every runtime's own sign-in: one "Native sign-in" option in the channel column. */
export const NATIVE_CHANNEL = "native";

/** The runtime product words a gateway launcher's name repeats ("RelayGate Codex", "Antigravity (RelayGate)"). */
const RUNTIME_WORDS = ["claude code", "claude", "codex cli", "codex", "antigravity cli", "antigravity", "agy", "gemini cli", "gemini", "opencode", "cursor"];

/** The engine a source runs: its declared runtime, else its engine folded to a runtime id. */
export function sourceRuntime(s: AxisSource): string {
  return agentId(s.runtime || s.engine || "");
}

/** The words of a gateway's name without the runtime it repeats, so one gateway serving several runtimes is one
 *  channel ("RelayGate Codex" and "Antigravity (RelayGate)" are both RelayGate). */
function gatewayName(name: string): string {
  let out = ` ${name} `;
  for (const w of RUNTIME_WORDS) out = out.replace(new RegExp(`[\\s(\\[]${w.replace(/\s/g, "\\s+")}[\\s)\\]]`, "gi"), " ");
  return out.replace(/[()[\]]/g, " ").replace(/\s+/g, " ").trim().replace(/^[·:\-–—/|\s]+|[·:\-–—/|\s]+$/g, "");
}

const channelKey = (label: string) => label.toLowerCase().replace(/[^a-z0-9\u00c0-\uffff]/g, "");

/** A runtime's own launcher: named as the runtime (or a known alias of it) with no channel of its own. */
function isNativeSource(s: AxisSource, runtime: string): boolean {
  if (s.channel) return s.channel === `native:${runtime}` || s.channel.startsWith("native:");
  const id = s.id.trim().toLowerCase();
  return agentId(id) === runtime && !/[_\s]/.test(s.id) && (id === runtime || agentId(id) !== id);
}

export interface AxisEntry {
  /** The source (provider or launcher) id. */
  id: string;
  runtime: string;
  channel: string;
  unavailable?: string;
  unavailableUntil?: string;
}

export interface AxisOption {
  id: string;
  label: string;
  /** Greyed: can't be chosen with the other dimensions picked now. */
  disabled?: boolean;
  unavailableUntil?: string;
  /** One short sentence why it is greyed. */
  reason?: string;
  /** Greyed but still choosable to see its models off and how to fix it (every route of it can't start here). */
  muted?: boolean;
}

export interface RouteAxes {
  entries: AxisEntry[];
  runtimes: AxisOption[];
  channels: (AxisOption & { runtimes: string[] })[];
}

/** The engine name people read: the product's own name, else the agent's. */
export function runtimeName(runtime: string): string {
  const known = runtimeLabel(runtime);
  return known && known !== runtime ? known : agentName(runtime);
}

/** Splits sources into the two route dimensions. A source whose name is a gateway never becomes an engine: the engine
 *  is always the runtime it runs. */
export function routeAxes(sources: readonly AxisSource[]): RouteAxes {
  const entries: AxisEntry[] = [];
  const runtimes: AxisOption[] = [];
  const channels: (AxisOption & { runtimes: string[] })[] = [];
  const taken = new Set<string>();
  for (const s of sources) {
    const runtime = sourceRuntime(s);
    if (!runtime) continue;
    let channel: string;
    let label: string;
    if (isNativeSource(s, runtime)) {
      channel = NATIVE_CHANNEL;
      label = t("ui-modelpanel.axis_native");
    } else {
      label = gatewayName(s.name) || s.name;
      channel = `gw:${channelKey(label) || s.id}`;
      // two sources of one runtime on one channel name stay apart: each is its own channel
      if (taken.has(`${runtime}\n${channel}`)) {
        channel = `gw:${s.id}`;
        label = s.name;
      }
    }
    taken.add(`${runtime}\n${channel}`);
    entries.push({ id: s.id, runtime, channel, ...(s.unavailable ? { unavailable: s.unavailable, unavailableUntil: s.unavailableUntil } : {}) });
    if (!runtimes.some((r) => r.id === runtime)) runtimes.push({ id: runtime, label: runtimeName(runtime) });
    const c = channels.find((x) => x.id === channel);
    if (c) {
      if (!c.runtimes.includes(runtime)) c.runtimes.push(runtime);
      // the gateway's own spelling ("RelayGate") over a launcher id's ("relaygate")
      if (c.id !== NATIVE_CHANNEL && label !== label.toLowerCase() && c.label === c.label.toLowerCase()) c.label = label;
    } else channels.push({ id: channel, label, runtimes: [runtime] });
  }
  // the native sign-in first, then gateways in the order they came
  channels.sort((a, b) => Number(b.id === NATIVE_CHANNEL) - Number(a.id === NATIVE_CHANNEL));
  return { entries, runtimes, channels };
}

/** The entry of a source id. */
export const entryOf = (axes: RouteAxes, id: string | undefined) => (id ? axes.entries.find((e) => e.id === id) : undefined);

/** The options with what the current engine and channel allow: a channel the engine has no route on is greyed and says
 *  which engines it serves; an engine stays selectable (it is the leading dimension: choosing it moves to a channel it
 *  runs on) but says when the current channel doesn't serve it; an engine or channel whose every route can't start here
 *  is greyed with that route's reason. */
export function axisChoices(axes: RouteAxes, sel: { runtime?: string; channel?: string }): { runtimes: AxisOption[]; channels: AxisOption[] } {
  const runtimes = axes.runtimes.map((r): AxisOption => {
    const own = axes.entries.filter((e) => e.runtime === r.id);
    if (own.length && own.every((e) => e.unavailable)) return { ...r, muted: true, reason: own[0].unavailable, ...(own.every((e) => e.unavailableUntil) ? { disabled: true, unavailableUntil: own[0].unavailableUntil } : {}) };
    if (sel.channel && !own.some((e) => e.channel === sel.channel)) return { ...r, reason: t("ui-modelpanel.axis_runtime_other_channel") };
    return r;
  });
  const channels = axes.channels.map((c): AxisOption => {
    const { runtimes: served, ...rest } = c;
    if (sel.runtime && !served.includes(sel.runtime)) {
      return { ...rest, disabled: true, reason: t("ui-modelpanel.axis_channel_not_runtime", { runtimes: served.map(runtimeName).join(" / ") }) };
    }
    const pair = axes.entries.find((e) => e.channel === c.id && (!sel.runtime || e.runtime === sel.runtime));
    if (pair?.unavailable) return { ...rest, muted: true, reason: pair.unavailable, ...(pair.unavailableUntil ? { disabled: true, unavailableUntil: pair.unavailableUntil } : {}) };
    return rest;
  });
  return { runtimes, channels };
}

/** The source for an engine and channel: that pair, else (a new engine) the engine's native sign-in, else its first
 *  route that can start, else its first. */
export function sourceFor(axes: RouteAxes, runtime: string, channel?: string): string | undefined {
  const own = axes.entries.filter((e) => e.runtime === runtime);
  return (
    own.find((e) => e.channel === channel)?.id ??
    own.find((e) => e.channel === NATIVE_CHANNEL && !e.unavailable)?.id ??
    own.find((e) => !e.unavailable)?.id ??
    own[0]?.id
  );
}

/** The engine · channel words of a source, for summaries ("Codex · RelayGate"). */
export function routeWords(axes: RouteAxes, id: string | undefined): string {
  const e = entryOf(axes, id);
  if (!e) return "";
  return [runtimeName(e.runtime), axes.channels.find((c) => c.id === e.channel)?.label].filter(Boolean).join(" · ");
}

/** The efforts listed in canonical order, each greyed when the model doesn't take it. */
export function effortChoicesFor(all: readonly string[], model: readonly string[] | undefined): AxisOption[] {
  return all.map((e) => (model && !model.includes(e) ? { id: e, label: e, disabled: true, reason: t("ui-modelpanel.axis_effort_not_model") } : { id: e, label: e }));
}
