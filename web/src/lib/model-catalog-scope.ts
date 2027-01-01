// Lightweight catalog-scope, launcher identity, and passive model-catalog subscription bridge.
// Keeps first-screen chat views off the full model-catalog fetch/display implementation (lib/session-models.ts,
// lib/assistant-models.ts) until a model pill or panel loads it; once loaded, session-models.ts registers its live
// reader here and triggers subscribers so ChatView immediately picks up replyAliases and mainDefault.
import { agentId, sessionAgent } from "./agent-kind";
import { ApiError, credentialOwner } from "./api";
import type { AgentModel, LauncherDefault, LauncherModels } from "./launcher-models";
import { chosenManager, defaultKnown, defaultManager } from "./manager-choice";
import type { Session } from "./types";

/** The key a Persona chat's pill opens its panel on (requestModelPicker): apart from an Agent's, which `/model` Enter
 *  opens, so the text still goes to a Persona chat as it is. */
export const assistantPickerKey = (mid: string, sid: string) => `assistant:${mid}/${sid}`;

/** The hub keeps a Persona chat's pick (`model_pick`, PUT / DELETE …/conversations/{id}/model). */
export const ASSISTANT_MODEL_PICK_FEATURE = "assistant_model_pick";

/** The hub accepts a native service tier with a conversation's first message. */
export const ASSISTANT_START_SERVICE_TIER_FEATURE = "assistant_start_service_tier";

// Model configuration prefixes launcher providers; a session names the same launcher without that prefix.
export const canonicalLauncher = (name: string) => (name.startsWith("launcher.") ? name.slice("launcher.".length) : name);

/** The launcher a running Persona session actually uses: its reported launcher, else its runtime instance or non-Claude engine. */
export function sessionActualLauncher(s: Session): string | undefined {
  if (s.launcher) return s.launcher;
  if (s.source_kind === "runtime" && s.source_instance_id) return s.source_instance_id;
  if (s.source_kind === "codex_app_server" || s.source_kind === "codex_history") return "codex";
  const agent = agentId(sessionAgent(s).agent);
  return agent !== "claude" ? agent : undefined;
}

/** The catalog host for a session owned by an AGY companion runtime. Its session has no terminal host. */
export function sessionModelHost(s: Session): "agy" | undefined {
  return s.source_kind === "runtime" && !s.host && (s.source_instance_id === "agy" || s.agent === "agy") ? "agy" : undefined;
}

type CatalogScope = { owner: string; manager?: string };
export const catalogScope = (purpose?: "assistant", defaultManagerOnly = false): CatalogScope => ({
  owner: credentialOwner(),
  manager: (purpose === "assistant" && !defaultManagerOnly ? chosenManager() : null) ?? (defaultKnown() ? defaultManager() : undefined),
});

/** The assistant's catalog scope, once a manager is picked or the roster has settled (including the old-hub fallback). */
export function assistantCatalogScope(defaultManagerOnly = false): string | undefined {
  const scope = catalogScope("assistant", defaultManagerOnly);
  return scope.manager ? JSON.stringify(scope) : undefined;
}

export const agentCatalogScope = (): string => JSON.stringify(catalogScope());

/** A message refused because the switch to another launcher it was to carry out first could not be (#5035,
 *  docs/protocol/protocol.md "Switching a running Agent to another provider": `switch_launcher_missing`,
 *  `switch_failed`…): nothing was typed and the switch was dropped. */
export const switchRefused = (e: unknown): boolean => e instanceof ApiError && e.status === 409 && Boolean(e.code?.startsWith("switch_"));

export interface SessionModelsReader {
  subscribe: (listener: () => void) => () => void;
  modelList: (mid: string, launcher: string, purpose?: "assistant", host?: string) => { list?: LauncherModels | null };
  replyAliases: (models: AgentModel[] | undefined, asked: string | undefined) => string[] | undefined;
  mainDefault: (mid: string) => LauncherDefault | null | undefined;
}

let activeReader: SessionModelsReader | null = null;
const passiveListeners = new Set<() => void>();
let readerUnsub: (() => void) | null = null;

function notifyPassive() {
  for (const listener of passiveListeners) listener();
}

/** Registers the full session-models reader once its chunk loads. */
export function registerSessionModelsReader(reader: SessionModelsReader): void {
  activeReader = reader;
  if (passiveListeners.size > 0 && !readerUnsub) {
    readerUnsub = reader.subscribe(notifyPassive);
  }
  notifyPassive();
}

export function subscribeLoadedModelLists(listener: () => void): () => void {
  passiveListeners.add(listener);
  if (activeReader && !readerUnsub) {
    readerUnsub = activeReader.subscribe(notifyPassive);
  }
  return () => {
    passiveListeners.delete(listener);
    if (passiveListeners.size === 0 && readerUnsub) {
      readerUnsub();
      readerUnsub = null;
    }
  };
}

export function readLoadedModelList(mid: string, launcher: string, purpose?: "assistant", host?: string): LauncherModels | null | undefined {
  return activeReader?.modelList(mid, launcher, purpose, host).list;
}

export function readLoadedReplyAliases(models: AgentModel[] | undefined, asked: string | undefined): string[] | undefined {
  return activeReader?.replyAliases(models, asked);
}

export function readLoadedMainDefault(mid: string): LauncherDefault | null | undefined {
  return activeReader?.mainDefault(mid);
}
