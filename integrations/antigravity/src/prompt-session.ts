interface PromptResult {
  stopReason?: string;
}

interface PromptOptions {
  cancelled: () => boolean;
  signal?: AbortSignal;
  expectedProc?: object;
  onSent?: () => void;
}

interface PromptTransport {
  proc: object;
  prompt(sessionId: string, blocks: readonly unknown[], options: PromptOptions): Promise<PromptResult>;
}

export async function runPromptSession(acp: PromptTransport, sessionId: string, blocks: readonly unknown[], options: {
  cancelled: () => boolean;
  stopping: () => boolean;
  drain: (pending: Promise<unknown>) => Promise<boolean>;
  stalled: () => void;
  steerWith: (send: (blocks: readonly unknown[], onSent: () => void) => void) => void;
  stopSteering: () => void;
}) {
  const { cancelled } = options;
  const child = acp.proc;
  const steers: Promise<PromptResult>[] = [];
  const controller = new AbortController();
  let result: PromptResult | undefined;
  let failure: unknown;
  try {
    const initial = acp.prompt(sessionId, blocks, { cancelled });
    initial.catch(() => {});
    options.steerWith((blocks, onSent) => {
      const pending = acp.prompt(sessionId, blocks, {
        cancelled, expectedProc: child, signal: controller.signal, onSent,
      });
      pending.catch(() => {});
      steers.push(pending);
    });
    result = await initial;
    while (steers.length && !cancelled()) result = await steers.shift();
  } catch (error) {
    failure = error;
  } finally {
    options.stopSteering();
    if (steers.length) {
      if (options.stopping() || (failure as { promptInactive?: boolean } | undefined)?.promptInactive || acp.proc !== child) {
        controller.abort(failure);
      } else if (!(await options.drain(Promise.allSettled(steers)))) {
        controller.abort(new Error("steered prompt drain timed out"));
        options.stalled();
      }
    }
  }
  return { result, failure };
}
