const GENERIC_AGENT_ERROR_RE = /^agent execution terminated due to error\.?$/i;
const INTERRUPTED_ERROR_RE = /^(?:api error:\s*)?the stream was interrupted\.?(?:\s+please continue\b.*)?$/is;
const STEP_DESYNC_RE =
  /^agent executor error: expected (?:pending )?tool step at index \d+, got (?:status CORTEX_STEP_STATUS_[A-Z_]+|CORTEX_STEP_TYPE_[A-Z_]+)$/;
const STREAMED_ERROR_RE = /^⚠ [A-Z][A-Z_]* \(code (\d{3})\): /;
const STREAMED_TRANSPORT_ERROR_RE =
  /^(?:API error \(attempt \d+\): )?transport error \([A-Za-z][A-Za-z0-9_]*, HTTP (\d{3})\): /;
// An exhausted model quota (HTTP 429) names no status in front: agy streams the provider's sentence at once, or its
// executor's wrapping of it after its own retries (#53376). The hub's AgyExhaustedText reads the same lines.
const STREAMED_QUOTA_RE =
  /^(?:You have exhausted your (?:quota|capacity) on this model\.?(?: (?:Your quota will reset after|Resets in) [\w ]+\.?)?|agent executor error: [^\n]*\bError 429, Message: [^\n]+, Status: RESOURCE_EXHAUSTED, Details: \[[^\n]*\])$/;
const VERIFICATION_REQUIRED_TEXT_RE = /^(?:⚠\uFE0F?\s*)?Verification Required\b/i;
const AUTH_REQUIRED_RE = /\bauth(?:entication)?[ _-]required\b/i;
const CAPACITY_UNAVAILABLE_RE = /\b(?:no capacity(?:\s+available)?|at capacity|capacity\s+(?:is\s+)?(?:temporarily\s+)?unavailable)\b/i;
// Antigravity's mediaresolve pre-request inline media budget error (24 MiB / 25,165,824 B hard limit across mixed
// video/image/media history). Non-transient: retries and in-place /compact context summarization hit the same limit.
const INLINE_MEDIA_BUDGET_RE =
  /mediaresolve:[^\n]*(?:inline media budget exceeded|request media exceeds limit)|request inline media budget exceeded|request media exceeds limit\s+\d+/i;
const STREAMED_INLINE_MEDIA_BUDGET_RE =
  /^(?:⚠\uFE0F?\s+)?((?:(?:pre-invocation hook:[^\n]*:\s*)?resolving message\[\d+\]\s+media:\s*)?mediaresolve:[^\n]*(?:inline media budget exceeded|request media exceeds limit)[^\n]*)$/i;
// The model service's bare HTTP 400: its whole generic message and nothing that names a cause (no ErrorInfo reason, no
// BadRequest field violation, no other words). Seen ending a turn that planned tool calls none of which ran; the same
// conversation usually goes on when asked again, so it is not the user's to fix like a 400 that names its cause.
// Antigravity CLI can wrap the bare status line with its transport error prefix (optionally after an attempt prefix).
const BARE_INVALID_ARGUMENT_RE =
  /^(?:(?:API error \(attempt \d+\): )?(?:transport error \((?:InvalidArgument|INVALID_ARGUMENT), HTTP 400\): (?:(?:Request contains an invalid argument\.?: )?INVALID_ARGUMENT \(code 400\): )?|INVALID_ARGUMENT \(code 400\): ))?Request contains an invalid argument\.?$/;
const EXPLICIT_INVALID_ARGUMENT_400_PREFIX_RE =
  /^(?:API error \(attempt \d+\): )?(?:transport error \((?:InvalidArgument|INVALID_ARGUMENT), HTTP 400\): |INVALID_ARGUMENT \(code 400\): )/;

const ENTITY_MISSING = "Requested entity was not found";
const NOT_FOUND = "NOT_FOUND (code 404): " + ENTITY_MISSING;
const WARNING = "⚠ " + NOT_FOUND;

const isStr = (value: unknown): value is string => typeof value === "string";
const trimStr = (value: unknown): string => (isStr(value) ? value.trim() : "");
const isEmptyOrNullArray = (value: unknown): boolean => value == null || (Array.isArray(value) && !value.length);
const matchesOptionalDot = (text: string, expected: string): boolean => text === expected || text === expected + ".";

function genericNotFound(text: unknown) {
  const line = trimStr(text).replace(/\.$/, "");
  return line === ENTITY_MISSING || line === NOT_FOUND;
}

// Buffer a possible warning while streaming. Only a complete line can trigger recovery.
export function streamedNotFound(text: string, partial = false) {
  const line = text.trim();
  return partial ? !!line && (WARNING + ".").startsWith(line) : matchesOptionalDot(line, WARNING);
}

const normStep = (value: unknown, prefix: RegExp): string => trimStr(value).toUpperCase().replace(prefix, "");
export const normalizeStepType = (type: unknown): string => normStep(type, /^CORTEX_STEP_TYPE_/);
export const normalizeStepSource = (source: unknown): string => normStep(source, /^CORTEX_STEP_SOURCE_/);
export const normalizeStepStatus = (status: unknown): string => normStep(status, /^CORTEX_STEP_STATUS_/);

export function isDoneStepStatus(status: unknown): boolean {
  const norm = normalizeStepStatus(status);
  return norm === "DONE" || norm === "FINISHED";
}

// A native error can also be exported beside the streamed warning. Only collapse
// an exact duplicate, never a more specific diagnostic or a permanent native verdict.
export function exportedNotFound(step: { type?: string; content?: string; error?: string; turn_error?: TurnErrorInfo }) {
  if (normalizeStepType(step.type) !== "ERROR_MESSAGE") return false;
  const native = step.turn_error;
  if (native && (native.turn_error_kind !== "transient" || native.turn_error_code)) return false;
  const texts = [step.error, step.content, native?.turn_error].filter(Boolean) as string[];
  return texts.length > 0 && texts.every((text) => matchesOptionalDot(text, NOT_FOUND));
}

export interface TurnErrorInfo {
  turn_error: string;
  turn_error_kind?: "usage_limit" | "transient" | "user";
  turn_error_code?:
    | "rate_limited"
    | "runtime_retry_stopped"
    | "runtime_step_desync"
    | "capacity_unavailable"
    | "upstream_invalid_argument"
    | "media_budget_exceeded";
  turn_error_resets_at?: string;
}

export interface ErrorDetailEntry {
  reason?: unknown;
  fieldViolations?: unknown;
  metadata?: {
    quotaResetTimeStamp?: unknown;
  };
}

export interface NativeErrorPayload {
  shortError?: unknown;
  modelErrorMessage?: unknown;
  userErrorMessage?: unknown;
  details?: unknown;
  errorCode?: unknown;
}

export interface NativeErrorStepInput {
  type?: unknown;
  status?: unknown;
  errorMessage?: {
    error?: NativeErrorPayload;
  };
  metadata?: {
    createdAt?: unknown;
  };
}

export interface RecoverDesyncOptions {
  recover?: boolean;
  tools?: readonly string[];
}

export interface NativeErrorStepResult {
  step_index: number;
  type: "ERROR_MESSAGE";
  status: "DONE";
  created_at: unknown;
  content: string;
  turn_error: TurnErrorInfo;
}

export type AuthRecoveryReason =
  | "failed"
  | "timeout"
  | "cooldown"
  | "paused"
  | "retry_exhausted"
  | "prompt_started"
  | "connection_changed"
  | "cancelled";

export interface NativeAuthError extends Error {
  code: "auth_required";
  authRecovery: AuthRecoveryReason;
  noPromptReplay: true;
}

function isObjectRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function acpResourceError(error: { code?: unknown; message?: unknown; data?: unknown }) {
  const data = isObjectRecord(error.data) ? error.data : undefined;
  const nested = isObjectRecord(data?.error) ? data.error : undefined;
  const tokens = [error.code, data?.code, data?.reason, data?.status, nested?.code, nested?.reason, nested?.status].map(
    (value) => (isStr(value) ? value.toLowerCase() : value),
  );
  const has = (value: unknown) => tokens.includes(value);
  const message = trimStr(error.message);
  // These are agy's own handle lookup failures, returned before it accepts a prompt.
  // A mention in arbitrary provider text or nested request data does not have that meaning.
  const missing = /^session[ _-]not[ _-]found(?:\. load it with session\/load)?\.?$/i.test(message);
  const invalid = /^invalid[ _-]session\.?$/i.test(message);
  const unreadable = /^failed to read session ([\da-f-]{36}); retry, or load it with session\/load\.?$/i.exec(message);
  const sessionId = unreadable?.[1];
  const lookupRefusal = missing || invalid || !!unreadable;
  const resourceError = has("model_not_found") || /\bmodel[ _-]not[ _-]found\b/i.test(message) ? "model_not_found"
    : has("session_not_found") || missing || unreadable ? "session_not_found"
    : has("invalid_session") || invalid ? "invalid_session"
    : has("not_found") || has(404) || /\b404\b/.test(message) ? "not_found"
    : "unknown";
  // Any conflicting delivery evidence takes precedence over the legacy lookup messages.
  const delivery = [data?.delivered, nested?.delivered].filter(value => value !== undefined);
  const rejectedBeforeDispatch = delivery.length ? delivery.every(value => value === "none") : lookupRefusal;
  return { resourceError, rejectedBeforeDispatch, sessionId };
}

function acpModelId(result: { models?: { currentModelId?: string }; configOptions?: unknown }) {
  const model = Array.isArray(result.configOptions)
    ? result.configOptions.find(option => option?.category === "model" || option?.id === "model")?.currentValue
    : undefined;
  return isStr(model) ? model : result.models?.currentModelId;
}

function acpErrorLog(stage: string, error: { code?: unknown; message?: unknown; data?: unknown }, model: unknown, notExecuted: boolean) {
  return JSON.stringify({
    event: "agy_acp_error",
    stage,
    // Model IDs and catalog names only. Never serialize upstream error text, data or request parameters.
    model: isStr(model) && /^[a-z0-9][a-z0-9 ._()+/-]{0,95}$/i.test(model) ? model : null,
    resource_error: acpResourceError(error).resourceError,
    rpc_code: Number.isSafeInteger(error.code) ? error.code : null,
    not_executed: notExecuted,
  });
}

function isInterruptedErrorText(text: unknown): boolean {
  return INTERRUPTED_ERROR_RE.test(trimStr(text));
}

function isInterruptedErrorStep(step: { type?: unknown; error?: unknown; content?: unknown } | null | undefined): boolean {
  return normalizeStepType(step?.type) === "ERROR_MESSAGE" && isInterruptedErrorText(step?.error || step?.content);
}

function isInlineMediaBudgetError(text: unknown): boolean {
  return INLINE_MEDIA_BUDGET_RE.test(trimStr(text));
}

// bareInvalidArgument: the words are the service's generic 400 and nothing more. Any detail that names a cause (a
// reason, a field violation, an entry that is not an object), or a provider message other than the generic one, keeps
// the error the user's to fix.
function bareInvalidArgument(text: string, details: readonly ErrorDetailEntry[], providerMessage?: unknown): boolean {
  if (!BARE_INVALID_ARGUMENT_RE.test(text.trim())) return false;
  if (providerMessage !== undefined && !BARE_INVALID_ARGUMENT_RE.test(trimStr(providerMessage))) {
    return false;
  }
  return details.every(
    (entry) =>
      isObjectRecord(entry) &&
      !(isStr(entry.reason) && entry.reason) &&
      isEmptyOrNullArray(entry.fieldViolations),
  );
}

function applyHttpErrorClassification(
  out: TurnErrorInfo,
  errorCode: number,
  details: readonly ErrorDetailEntry[] = [],
  providerMessage?: unknown,
): void {
  if (isInlineMediaBudgetError(out.turn_error)) {
    out.turn_error_kind = "user";
    out.turn_error_code = "media_budget_exceeded";
    return;
  }
  if (errorCode === 400 && !out.turn_error_kind && !out.turn_error_code && bareInvalidArgument(out.turn_error, details, providerMessage)) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "upstream_invalid_argument";
    return;
  }
  const is4xx = errorCode >= 400 && errorCode < 500;
  if (errorCode === 429) {
    out.turn_error_code = "rate_limited";
  }
  if (is4xx && ![401, 408, 429].includes(errorCode) && !out.turn_error_kind) {
    out.turn_error_kind = "user";
    const reason = details.find((entry) => isStr(entry?.reason) && entry.reason)?.reason as string | undefined;
    if (reason && !out.turn_error.includes(reason)) {
      out.turn_error += ` (${reason})`;
    }
  }
  if (
    !out.turn_error_kind &&
    !out.turn_error_code &&
    !is4xx &&
    (errorCode === 503 || CAPACITY_UNAVAILABLE_RE.test(out.turn_error))
  ) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "capacity_unavailable";
  }
}

// Malformed details and conflicting native messages cannot vouch for a retry.
function bareNativeNotFound(err: NativeErrorPayload, provider?: Record<string, unknown>) {
  if (![err.shortError, err.modelErrorMessage].every(v => v == null || v === "" || genericNotFound(v))) return false;
  if (err.details == null || err.details === "") return true;
  return !!provider && (provider.code ?? 404) === 404 &&
    (provider.status ?? "NOT_FOUND") === "NOT_FOUND" &&
    (provider.message == null || genericNotFound(provider.message)) && provider.reason == null &&
    isEmptyOrNullArray(provider.details);
}

function nativeErrorStep(
  step: NativeErrorStepInput | null | undefined,
  stepIndex: number,
  recoverOpts?: RecoverDesyncOptions,
): NativeErrorStepResult | null {
  if (
    step?.type !== "CORTEX_STEP_TYPE_ERROR_MESSAGE" ||
    (isStr(step.status) && /^CORTEX_STEP_STATUS_CANCELL?ED$/.test(step.status))
  ) {
    return null;
  }
  const err = step.errorMessage?.error;
  if (!err) return null;
  const isGeneric = (v: unknown) => GENERIC_AGENT_ERROR_RE.test(trimStr(v));
  let message = err.userErrorMessage || err.modelErrorMessage || err.shortError;
  if (isGeneric(message)) {
    message = [err.shortError, err.modelErrorMessage].find((v) => trimStr(v) && !isGeneric(v)) || message;
  }
  const trimmedMessage = trimStr(message);
  if (!trimmedMessage || isInterruptedErrorText(trimmedMessage)) {
    return null;
  }
  const turnError: TurnErrorInfo = { turn_error: trimmedMessage };
  let parsedDetails: unknown;
  try {
    parsedDetails = isStr(err.details) ? JSON.parse(err.details) : err.details;
  } catch {
    // Ignore malformed JSON details in provider error payloads.
  }
  const errorContainer = isObjectRecord(parsedDetails) && isObjectRecord(parsedDetails.error) ? parsedDetails.error : undefined;
  const detailEntries: ErrorDetailEntry[] = Array.isArray(errorContainer?.details)
    ? (errorContainer.details as ErrorDetailEntry[])
    : [];
  const quotaReset = detailEntries.find((entry) => entry?.reason === "QUOTA_EXHAUSTED")?.metadata?.quotaResetTimeStamp;
  if (isStr(quotaReset) && Number.isFinite(Date.parse(quotaReset))) {
    turnError.turn_error_kind = "usage_limit";
    turnError.turn_error_resets_at = new Date(quotaReset).toISOString();
  } else if (VERIFICATION_REQUIRED_TEXT_RE.test(turnError.turn_error)) {
    turnError.turn_error_kind = "user";
  }
  const rawErrorCode = Number(err.errorCode);
  if (rawErrorCode === 404 && !turnError.turn_error_kind && genericNotFound(turnError.turn_error) &&
      bareNativeNotFound(err, errorContainer)) {
    turnError.turn_error_kind = "transient";
  }
  const isPos = (n: number) => Number.isFinite(n) && n > 0;
  const providerErrorCode = Number(errorContainer?.code);
  const effectiveErrorCode = isPos(rawErrorCode)
    ? rawErrorCode
    : (!isPos(providerErrorCode) || providerErrorCode === 400) &&
        EXPLICIT_INVALID_ARGUMENT_400_PREFIX_RE.test(turnError.turn_error)
      ? 400
      : rawErrorCode;
  applyHttpErrorClassification(turnError, effectiveErrorCode, detailEntries, errorContainer?.message);
  // Name the planned tool steps the runtime cancelled after the refusal, only when the caller vouches for them as it
  // does for a desync (the turn's own steps, not a cancel by the user or the companion).
  if (recoverOpts?.recover) {
    const desync = STEP_DESYNC_RE.test(turnError.turn_error);
    if (
      recoverOpts.tools?.length &&
      (turnError.turn_error_code === "upstream_invalid_argument" || (desync && /CANCELL?ED$/.test(turnError.turn_error)))
    ) {
      turnError.turn_error += ` (not run: ${recoverOpts.tools.join(", ")})`;
    }
    if (desync) {
      turnError.turn_error_kind = "transient";
      turnError.turn_error_code = "runtime_step_desync";
    }
  }
  return {
    step_index: stepIndex,
    type: "ERROR_MESSAGE",
    status: "DONE",
    created_at: step.metadata?.createdAt,
    content: turnError.turn_error,
    turn_error: turnError,
  };
}

function streamedErrorInfo(text: unknown): TurnErrorInfo | null {
  const trimmed = trimStr(text);
  // The warning prefix distinguishes a terminal signal from quoted prose.
  // With no native cause, do not guess that it is safe to replay the input.
  const warning = /^⚠\uFE0F?\s+([^\n]+)$/.exec(trimmed)?.[1];
  if (warning) {
    if (GENERIC_AGENT_ERROR_RE.test(warning) || (!warning.startsWith("⚠") && VERIFICATION_REQUIRED_TEXT_RE.test(warning))) {
      return { turn_error: warning, turn_error_kind: "user" };
    }
    const match = STREAMED_ERROR_RE.exec(trimmed);
    const code = match?.[1] ?? STREAMED_TRANSPORT_ERROR_RE.exec(warning)?.[1];
    if (code || STREAMED_QUOTA_RE.test(warning)) {
      const turnError: TurnErrorInfo = { turn_error: warning };
      if (match && streamedNotFound(trimmed)) turnError.turn_error_kind = "transient";
      applyHttpErrorClassification(turnError, code ? Number(code) : 429);
      return turnError;
    }
  }
  const mediaMatch = STREAMED_INLINE_MEDIA_BUDGET_RE.exec(trimmed);
  if (mediaMatch?.[1]) {
    return {
      turn_error: mediaMatch[1],
      turn_error_kind: "user",
      turn_error_code: "media_budget_exceeded",
    };
  }
  return null;
}

// Inspect only protocol error discriminators; never copy provider payloads into recovery errors.
function isAuthenticationRequired(error: unknown): boolean {
  return (
    !!error &&
    typeof error === "object" &&
    [
      (error as { code?: unknown }).code,
      (error as { message?: unknown }).message,
      (error as { data?: { code?: unknown } }).data?.code,
      (error as { data?: { reason?: unknown } }).data?.reason,
      (error as { data?: { error?: { code?: unknown } } }).data?.error?.code,
    ].some((value) => isStr(value) && AUTH_REQUIRED_RE.test(value))
  );
}

const AUTH_RECOVERY_MESSAGES: Record<AuthRecoveryReason, string> = {
  failed: "Native Antigravity authentication refresh failed. Sign in with the CLI before retrying.",
  timeout: "Native Antigravity authentication refresh timed out. Sign in with the CLI before retrying.",
  cooldown: "Native Antigravity authentication refresh is cooling down after a failed attempt. Try again later.",
  paused:
    "Native Antigravity automatic sign-in recovery is paused after a failed interactive attempt. Sign in with the CLI, or let the network recover; a completed conversation or a new CLI sign-in resumes it.",
  retry_exhausted: "Native Antigravity still requires authentication after refresh. Sign in with the CLI before retrying.",
  prompt_started: "Antigravity requires authentication after prompt activity. The prompt was not replayed.",
  connection_changed: "Antigravity connection changed during authentication refresh. The request was not replayed.",
  cancelled: "Antigravity prompt was cancelled during authentication refresh. The prompt was not replayed.",
};

function nativeAuthError(reason: AuthRecoveryReason): NativeAuthError {
  return Object.assign(new Error(AUTH_RECOVERY_MESSAGES[reason]), {
    code: "auth_required" as const,
    authRecovery: reason,
    noPromptReplay: true as const,
  });
}

export {
  acpErrorLog,
  acpModelId,
  acpResourceError,
  isAuthenticationRequired,
  isInlineMediaBudgetError,
  isInterruptedErrorStep,
  isInterruptedErrorText,
  nativeAuthError,
  nativeErrorStep,
  streamedErrorInfo,
};
