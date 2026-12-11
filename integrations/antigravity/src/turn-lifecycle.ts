import { createHash } from "node:crypto";
import { isBackgroundReport } from "./background.js";
import { completedReply, modelWork } from "./map.js";

export const BG_WAIT_GRACE_MS = 5_000;
export const TURN_COMPLETION = ".persona-turn-completion";

export interface TurnStep {
  step_index?: number;
  type?: string;
  status?: string;
  source?: string;
  created_at?: string;
  content?: string;
  tool_calls?: readonly unknown[];
  truncated_fields?: readonly string[];
}

interface ExportedTurn {
  history: string;
  branch: string;
  steps: readonly TurnStep[];
}

interface TurnActivity {
  exportedBaseMax?: number;
  lastBgReplyIndex?: number;
  backgroundReportIndex?: number;
  wakeCheckedMax?: number;
  bgSettledIndex?: number;
  lastSessionUpdateAt: number;
  streamingText: string;
  activeThoughtStep: TurnStep | null;
  pendingThought: string;
  liveSteps: readonly TurnStep[];
  failed?: boolean;
  cancelled?: boolean;
  inactive?: boolean;
  pendingDetach?: boolean;
}

export function explicitInput(step: TurnStep): boolean {
  return step.type === "USER_INPUT" && (!step.source || step.source === "USER_EXPLICIT");
}

export function explicitInputs(steps: readonly TurnStep[]): number {
  return steps.filter(explicitInput).length;
}

export function captureTurnInputCursor(base: ExportedTurn, pending: readonly TurnStep[], exported: ExportedTurn, max: number) {
  return {
    exportedBaseMax: max,
    exportBranch: exported.branch,
    wakeCheckedMax: max,
    inputCount: explicitInputs(base.steps) + explicitInputs(pending) + 1,
    exportBaseInputs: explicitInputs(exported.steps),
  };
}

export function isRelevantTurnStep(step: TurnStep | undefined): boolean {
  const type = step?.type;
  return type === "USER_INPUT" || type === "PLANNER_RESPONSE" || type === "GENERIC" || type === "ERROR_MESSAGE";
}

export function lastRelevantStep(steps: readonly TurnStep[]): TurnStep | undefined {
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i];
    if (isRelevantTurnStep(step)) return step;
  }
  return undefined;
}

function truncatedReply(step: TurnStep, content: string) {
  if (!step.truncated_fields?.includes("content")) return;
  const [head, tail, extra] = content.split(/<truncated \d+ bytes>/);
  const omitted = /<truncated (\d+) bytes>/.exec(content)?.[1];
  if (head === undefined || tail === undefined || extra !== undefined || !omitted ||
      head.trimEnd().length < 8 || tail.trimStart().length < 8) return;
  return {
    bytes: Buffer.byteLength(head) + Number(omitted) + Buffer.byteLength(tail),
    prefix: head.trimEnd().slice(0, 8),
    suffix: tail.trimStart().slice(-8),
  };
}

export function replyMatchesStep(step: TurnStep, reply: string): boolean {
  const content = String(step.content ?? "").trim();
  if (content === reply) return true;
  const truncated = truncatedReply(step, content);
  return !!truncated && truncated.bytes === Buffer.byteLength(reply) &&
    reply.startsWith(truncated.prefix) && reply.endsWith(truncated.suffix);
}

function hasForegroundWork(turn: TurnActivity): boolean {
  return turn.activeThoughtStep != null || !!turn.pendingThought.trim() ||
    turn.liveSteps.some((step) => step.status === "RUNNING" && !!step.tool_calls?.length);
}

function canSettle(turn: TurnActivity): boolean {
  return turn.bgSettledIndex === undefined && !turn.failed && !turn.cancelled && !turn.inactive && !turn.pendingDetach;
}

export function backgroundWaitTurnIdle(turn: TurnActivity, graceMs: number, now = Date.now()): boolean {
  return canSettle(turn) && now - turn.lastSessionUpdateAt >= graceMs && !!turn.streamingText.trim() && !hasForegroundWork(turn);
}

export function quietSettleDue(turn: TurnActivity, quietMs: number, now = Date.now()): boolean {
  return quietMs > 0 && now - turn.lastSessionUpdateAt >= quietMs && canSettle(turn);
}

interface BackgroundTasks {
  runningAll?: readonly { started_at: string }[];
  running?: readonly { started_at: string }[];
}

interface CompletionCursor {
  baseMaxIndex: number;
  inputCount: number;
  branch: string;
}

function alignedStep(last: TurnStep | undefined, exported: ExportedTurn, cursor: CompletionCursor): last is TurnStep & { step_index: number } {
  return last?.step_index !== undefined && Number.isInteger(last.step_index) && last.step_index > cursor.baseMaxIndex &&
    exported.branch === cursor.branch && explicitInputs(exported.steps) === cursor.inputCount;
}

interface ForegroundCompletion {
  cursor: CompletionCursor;
  history: string;
  index: number;
  replyText: string;
  quiet: boolean;
}

export function selectForegroundCompletion(turn: TurnActivity & { inputCount: number; exportBranch: string }, exported: ExportedTurn, options: {
  now?: number;
  graceMs: number;
  quietMs: number;
  since: number;
  blocked: boolean;
  tasks: () => BackgroundTasks;
}): ForegroundCompletion | undefined {
  const { now = Date.now(), graceMs, quietMs, since } = options;
  const base = turn.exportedBaseMax;
  if (options.blocked || base === undefined || !Number.isInteger(base) || !canSettle(turn)) return undefined;
  const stream = turn.streamingText.trim();
  const silence = now - turn.lastSessionUpdateAt;
  const fastDue = !!stream && silence >= graceMs;
  const quietDue = quietMs > 0 && silence >= quietMs;
  if ((!fastDue && !quietDue) || hasForegroundWork(turn)) return undefined;

  const cursor = {
    baseMaxIndex: Math.max(base, turn.wakeCheckedMax ?? base, turn.lastBgReplyIndex ?? base, turn.backgroundReportIndex ?? base),
    inputCount: turn.inputCount,
    branch: turn.exportBranch,
  };
  const last = lastRelevantStep(exported.steps);
  if (!last || !completedReply(last) || !alignedStep(last, exported, cursor)) return undefined;

  const streamMatches = !!stream && replyMatchesStep(last, stream);
  let quick = false;
  if (fastDue && streamMatches) {
    const tasks = options.tasks();
    const running = tasks.runningAll ?? tasks.running;
    quick = Array.isArray(running) && running.some((task) => Date.parse(task.started_at) >= since);
  }
  if (!quick && !quietDue) return undefined;

  // Keep a complete stream that the truncated export proves. A complete export already has the authoritative text.
  const replyText = streamMatches && last.truncated_fields?.includes("content") ? stream : last.content.trim();
  return { cursor, history: exported.history, index: last.step_index, replyText, quiet: !quick };
}

export function findNewBackgroundReport(rawId: string, turn: TurnActivity & { reportScanSteps?: WeakRef<readonly TurnStep[]> }, steps: readonly TurnStep[]): number | undefined {
  const seen = turn.backgroundReportIndex ?? turn.exportedBaseMax;
  if (seen === undefined || !Number.isInteger(seen) || turn.reportScanSteps?.deref() === steps) return;
  turn.reportScanSteps = new WeakRef(steps);
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i]!;
    const index = step.step_index ?? i;
    if (index <= seen) break;
    if (isBackgroundReport(step, rawId)) return index;
  }
  return undefined;
}

interface LiveWake {
  reply: TurnStep | null;
  sys?: TurnStep;
  idx?: number;
  hasWork?: boolean;
  steer?: TurnStep;
}

interface WakeScan {
  steps: WeakRef<readonly TurnStep[]>;
  isPrompt: boolean;
  checked: number;
  baseInputs: number;
  deferred: number;
  inputCount: number;
  wakes: LiveWake[];
}

export function scanLiveWakes(turn: {
  exportedBaseMax: number;
  wakeCheckedMax: number;
  inputCount: number;
  priorPending: readonly TurnStep[];
  deferredSteers?: readonly { ordinal: number }[];
  wakeScan?: WakeScan;
}, steps: readonly TurnStep[], isPrompt: boolean, baseInputs = 0): LiveWake[] {
  const cached = turn.wakeScan;
  const deferred = turn.deferredSteers?.length || 0;
  if (cached?.steps.deref() === steps && cached.isPrompt === isPrompt && cached.checked === turn.wakeCheckedMax &&
      cached.baseInputs === baseInputs && cached.deferred === deferred && cached.inputCount === turn.inputCount) return cached.wakes;
  let steerAt = 0;
  const wakes: LiveWake[] = [];
  let inputs = baseInputs;
  let delivered: TurnStep | null = null;
  let lastWake: LiveWake | null = null;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i]!;
    const index = step.step_index ?? i;
    if (explicitInput(step)) {
      inputs++;
      if (!isPrompt && index > turn.exportedBaseMax) break;
      if (index > turn.exportedBaseMax && inputs === turn.deferredSteers?.[steerAt]?.ordinal) {
        wakes.push({ reply: delivered, steer: step });
        steerAt++;
        delivered = null;
      }
    }
    if (index <= turn.exportedBaseMax) continue;
    if (isPrompt && inputs > turn.inputCount) break;
    if (isPrompt && turn.priorPending.length && inputs !== turn.inputCount) continue;
    if (step.type === "SYSTEM_MESSAGE") {
      if (delivered && index > turn.wakeCheckedMax) {
        lastWake = { reply: delivered, sys: step, idx: index, hasWork: false };
        wakes.push(lastWake);
        delivered = null;
      }
    } else if (modelWork(step)) {
      if (lastWake) lastWake.hasWork = true;
      delivered = completedReply(step) ? step : null;
    }
  }
  turn.wakeScan = { steps: new WeakRef(steps), isPrompt, checked: turn.wakeCheckedMax, baseInputs, deferred, inputCount: turn.inputCount, wakes };
  return wakes;
}

function textHash(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function replyHash(history: string, index: number | undefined, reply: string): string {
  return textHash([history, index, reply].join("|"));
}

function edgeHash(history: string, index: number | undefined, bytes: number, prefix: string, suffix: string): string {
  return textHash([history, index, "edges", bytes, prefix, suffix].join("|"));
}

function idleHash(history: string, step: TurnStep): string {
  const content = typeof step.content === "string" ? step.content.trim() : "";
  return textHash([history, step.step_index, "GENERIC", step.created_at || "", content].join("|"));
}

type CompletionEvidence = { idle: string; full?: never; edges?: never } | { idle?: never; full: string; edges?: string };

export function turnCompletionEvidence(history: string, last: TurnStep | undefined): CompletionEvidence | null {
  if (!last) return null;
  const index = last.step_index;
  if (last.type === "GENERIC" && last.status === "DONE" && Number.isInteger(index)) {
    return { idle: idleHash(history, last) };
  }
  if (!completedReply(last)) return null;
  const text = last.content.trim();
  const full = replyHash(history, index, text);
  const truncated = truncatedReply(last, text);
  return truncated
    ? { full, edges: edgeHash(history, index, truncated.bytes, truncated.prefix, truncated.suffix) }
    : { full };
}

function countGenericAfter(steps: readonly TurnStep[], floor: number): number {
  let count = 0;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i]!;
    if (step.type === "GENERIC" && (step.step_index ?? i) > floor) count++;
  }
  return count;
}

type SettledTurn = CompletionCursor & { persistedKey: string } &
  ({ kind: "idle"; toolResults: number } | { kind: "done"; replyText: string; index?: number });
type CompletionStatus = "done" | "idle" | "";

interface MarkerAccess {
  read(rawId: string): string | undefined;
  write(rawId: string, value: string): void;
}

export function createTurnCompletions(markers: MarkerAccess) {
  const settledTurns = new Map<string, SettledTurn>();

  function writeSettledMarker(rawId: string, history: string, index: number, reply: string) {
    const full = replyHash(history, index, reply);
    const edges = edgeHash(history, index, Buffer.byteLength(reply), reply.slice(0, 8), reply.slice(-8));
    markers.write(rawId, `${full}:${edges}`);
  }

  function readTurnCompletion(rawId: string, evidence: () => CompletionEvidence | null): CompletionStatus {
    const value = markers.read(rawId);
    if (!value) return "";
    const match = evidence();
    if (!match) return "";
    if (value.startsWith("idle:")) return match.idle === value.slice(5) ? "idle" : "";
    const [full, edges] = value.split(":");
    return match.full === full || (edges && match.edges === edges) ? "done" : "";
  }

  function rememberSettledTurn(rawId: string, turn: {
    base: ExportedTurn;
    streamingText: string;
    bgSettledIndex?: number;
    exportedBaseMax: number;
    inputCount: number;
    toolActivity?: boolean;
    liveSteps: readonly TurnStep[];
    liveToolsById: ReadonlyMap<string, unknown>;
  }, exported: ExportedTurn | null, index?: number) {
    // The native prompt can return after foreground settlement. Its stream has already been recorded.
    if (turn.bgSettledIndex !== undefined) return;
    const receipt = {
      baseMaxIndex: turn.exportedBaseMax,
      inputCount: turn.inputCount,
      branch: exported?.branch ?? turn.base.branch ?? "",
      persistedKey: "",
    };
    const replyText = turn.streamingText.trim();
    if (replyText) {
      const history = exported?.history ?? turn.base.history;
      if (index !== undefined && Number.isInteger(index)) {
        writeSettledMarker(rawId, history, index, replyText);
        if (exported) receipt.persistedKey = `${history}|${index}`;
      }
      settledTurns.set(rawId, { ...receipt, kind: "done", replyText });
      return;
    }
    if (!turn.toolActivity) return;
    const toolResults = turn.liveSteps.filter((step) => step.type === "GENERIC" && step.status === "DONE").length;
    if (toolResults === 0 || toolResults < turn.liveToolsById.size) return;
    const last = exported && lastRelevantStep(exported.steps);
    if (exported && last?.type === "GENERIC" && last.status === "DONE" && alignedStep(last, exported, receipt) &&
        countGenericAfter(exported.steps, receipt.baseMaxIndex) === toolResults) {
      markers.write(rawId, `idle:${idleHash(exported.history, last)}`);
      receipt.persistedKey = `${exported.history}|${last.step_index}`;
    }
    settledTurns.set(rawId, { ...receipt, kind: "idle", toolResults });
  }

  function rememberForeground(rawId: string, completion: ForegroundCompletion) {
    const { cursor, index, history, replyText } = completion;
    writeSettledMarker(rawId, history, index, replyText);
    settledTurns.set(rawId, { ...cursor, kind: "done", index, replyText, persistedKey: `${history}|${index}` });
  }

  function matchesSettledTurn(rawId: string, transcript: ExportedTurn): CompletionStatus {
    const settled = settledTurns.get(rawId);
    if (!settled) {
      return readTurnCompletion(rawId, () => turnCompletionEvidence(transcript.history, lastRelevantStep(transcript.steps)));
    }
    const last = lastRelevantStep(transcript.steps);
    if (alignedStep(last, transcript, settled)) {
      const key = `${transcript.history}|${last.step_index}`;
      if (settled.kind === "done" && (settled.index === undefined || settled.index === last.step_index) &&
          completedReply(last) && replyMatchesStep(last, settled.replyText)) {
        if (settled.persistedKey !== key) {
          writeSettledMarker(rawId, transcript.history, last.step_index, settled.replyText);
          settled.persistedKey = key;
        }
        return "done";
      }
      if (settled.kind === "idle" && last.type === "GENERIC" && last.status === "DONE" &&
          countGenericAfter(transcript.steps, settled.baseMaxIndex) === settled.toolResults &&
          (!settled.persistedKey || settled.persistedKey === key)) {
        if (!settled.persistedKey) {
          markers.write(rawId, `idle:${idleHash(transcript.history, last)}`);
          settled.persistedKey = key;
        }
        return "idle";
      }
    }
    return readTurnCompletion(rawId, () => turnCompletionEvidence(transcript.history, last));
  }

  return { settledTurns, readTurnCompletion, rememberSettledTurn, rememberForeground, matchesSettledTurn };
}
