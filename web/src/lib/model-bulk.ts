import { api, ApiError } from "./api";
import { MANAGER_HEADER } from "./manager-choice";

export type ModelBulkSkipCode =
  | "already_matches"
  | "incompatible"
  | "read_only"
  | "triage_in_use"
  | "no_active_profile"
  | "launcher_required"
  | "invalid_model";

export interface ModelBindingSummary {
  provider?: string;
  provider_name?: string;
  model?: string;
  effort?: string;
}

export interface ModelSwitchAllRequest {
  provider: string;
  model?: string;
  effort?: string;
  include_sub_purposes: boolean;
  include_tiers: boolean;
  clear_conversation_picks: boolean;
  clear_routine_overrides: boolean;
  dry_run: boolean;
}

export interface ModelBulkPurposeChange {
  purpose_id: string;
  name: string;
  sub_purpose?: boolean;
  before: ModelBindingSummary;
  after: ModelBindingSummary;
}

export interface ModelBulkTierChange {
  tier: string;
  before: ModelBindingSummary;
  after: ModelBindingSummary;
}

export interface ModelBulkSkippedItem {
  purpose_id?: string;
  tier?: string;
  name: string;
  sub_purpose?: boolean;
  code: ModelBulkSkipCode;
  reason: string;
}

export interface ModelConversationPickOverride {
  session_id: string;
  machine_id?: string;
  title: string;
  current: ModelBindingSummary;
  logical?: boolean;
}

export interface ModelRoutineOverride {
  task_id: string;
  title: string;
  current: ModelBindingSummary;
}

export interface ModelOverridesSummary {
  conversation_picks: ModelConversationPickOverride[];
  routine_overrides: ModelRoutineOverride[];
}

export interface ModelSwitchAllResponse {
  dry_run: boolean;
  applied: boolean;
  target: ModelBindingSummary;
  active_profile_id?: string;
  active_profile_name?: string;
  purposes: ModelBulkPurposeChange[];
  tiers: ModelBulkTierChange[];
  skipped: ModelBulkSkippedItem[];
  conversation_picks: ModelConversationPickOverride[];
  routine_overrides: ModelRoutineOverride[];
  rollback_available: boolean;
  rollback_id?: string;
}

export interface ModelResetOverridesRequest {
  clear_conversation_picks: boolean;
  clear_routine_overrides: boolean;
  dry_run: boolean;
}

export interface ModelResetOverridesResponse {
  dry_run: boolean;
  applied: boolean;
  conversation_picks: ModelConversationPickOverride[];
  routine_overrides: ModelRoutineOverride[];
}

const managerHeaders = (manager?: string) => (manager ? { [MANAGER_HEADER]: manager } : undefined);

/** Returns current locked conversation picks & scheduled task overrides, or null on an older hub (404). */
export async function modelOverrides(manager?: string, signal?: AbortSignal): Promise<ModelOverridesSummary | null> {
  try {
    return await api<ModelOverridesSummary>("/model-config/overrides", {
      headers: managerHeaders(manager),
      signal,
      dedupe: false,
    });
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

export function switchAllModels(req: ModelSwitchAllRequest, manager?: string): Promise<ModelSwitchAllResponse> {
  return api<ModelSwitchAllResponse>("/model-config/switch-all", {
    method: "POST",
    body: JSON.stringify(req),
    headers: managerHeaders(manager),
  });
}

export function resetModelOverrides(req: ModelResetOverridesRequest, manager?: string): Promise<ModelResetOverridesResponse> {
  return api<ModelResetOverridesResponse>("/model-config/reset-overrides", {
    method: "POST",
    body: JSON.stringify(req),
    headers: managerHeaders(manager),
  });
}

export function formatBindingSummary(
  binding: ModelBindingSummary | undefined,
  effortLabel: (effort: string) => string,
  emptyLabel: string,
): string {
  if (!binding) return emptyLabel;
  const parts = [
    binding.provider_name || binding.provider,
    binding.model,
    binding.effort ? effortLabel(binding.effort) : "",
  ].filter(Boolean);
  return parts.join(" · ") || emptyLabel;
}
