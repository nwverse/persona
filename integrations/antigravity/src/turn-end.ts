// The line about a turn that did work and ended with no reply (#41315): why it stopped, on which launcher and with which
// model. It has counts and names only, never words of the conversation. The node writes the same line for Claude Code
// (server/internal/node/assistant/turnend).

interface EndStep {
  type?: string;
  content?: unknown;
  tool_calls?: readonly { name?: unknown }[];
}

const STOP_REASONS = new Set(["end_turn", "max_tokens", "max_turn_requests", "refusal"]);
const CLOSES_ROUND = /(?:^|[_./])(?:supervision_finish|schedule_run_quiet)$/;

/** What the latest input's steps did: their tool calls, and the length of the reply after the last of them. A call that
 *  only closes a round leaves the words before it standing as the reply. */
export function workOf(steps: readonly EndStep[]) {
  let reply = 0, tools = 0, open = true, last = "none";
  for (let i = steps.length - 1; i >= 0 && steps[i]!.type !== "USER_INPUT"; i--) {
    const step = steps[i]!, calls = step.tool_calls ?? [], planner = step.type === "PLANNER_RESPONSE";
    if (last === "none") last = step.type === "GENERIC" || calls.length ? "tool_use" : planner ? "thinking" : "other";
    tools += calls.length;
    if (calls.some(call => !CLOSES_ROUND.test(String(call?.name)))) open = false;
    if (open && !reply && planner && typeof step.content === "string") reply = [...step.content.trim()].length;
  }
  return { reply, tools, last };
}

/** What a turn did that ended with no reply after some work; undefined for any other turn. One that did nothing is not
 *  one: it is retried, then an error. Nor is one that was stopped, a compaction, one whose reply was already handed over
 *  (yielded), or supervision's silent finish, which has nothing to say by design. */
export function workWithoutReply(turn: {
  liveSteps: readonly EndStep[]; streamingText: string; yielded?: boolean; compaction?: unknown; silentFinishReady?: boolean;
}, stop?: string) {
  if (stop === "cancelled" || turn.yielded || turn.compaction || turn.silentFinishReady || turn.streamingText.trim()) return;
  const work = workOf(turn.liveSteps);
  return work.reply || !work.tools ? undefined : work;
}

// A name as one word: what is in quotes is taken out of a log line before it goes to a log service.
const word = (name?: string) => (name || "-").replace(/[^\w.:/@-]/g, "_").slice(0, 80);

/** The line about such a turn. recorded is the length of the reply in Antigravity's own record:
 *  above 0, it had one and did not send it here. */
export function turnEndLine(work: ReturnType<typeof workOf>, end: {
  launcher: string; asked?: string; reported?: string; stop?: string; recorded: number; background: boolean; elapsedMs: number;
}) {
  const stop = !end.stop ? "none" : STOP_REASONS.has(end.stop) ? end.stop : "other";
  return `turn_end_without_text runtime=agy launcher=${word(end.launcher)} asked_model=${word(end.asked)} reported_model=${word(end.reported)} ` +
    `stop=${stop} tools=${work.tools} last_step=${work.last} runtime_text_chars=${end.recorded} background=${end.background} elapsed_ms=${Math.round(end.elapsedMs)}`;
}
