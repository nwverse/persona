// Close Space… (#19207) from a space's menu: the hub closes a whole space in one guarded operation (#19146,
// `POST /api/v1/machines/{mid}/spaces/close`, docs/protocol/protocol.md "Close a space"). Its preview says what happens to
// each Agent and to the workspace; the web shows that, confirms with the preview's token and offers the answer's undo
// token in the toast, as the iPhone does (CloseSpace.swift). The rules (which Agents count, what is busy, when the
// workspace closes) are the hub's: this names the space and the dialog shows the answers.
import type { SpaceLike } from "./agent-filter";
import { api, enc } from "./api";
import type { Session } from "./types";

/** The space a Close Space… names: its computer, its Agents and its terminal workspace, if it has one. */
export type SpaceCloseTarget = { machineId: string; name: string; sessions: string[]; workspaceId?: string; kind?: string };

export type SpaceCloseAgent = { session_id: string; title: string; outcome: string; reason?: string; archived?: boolean };
export type SpaceCloseWorkspace = { workspace_id: string; kind: string; action: string; path?: string; worktree?: boolean; branch?: string; dirty?: number; reason?: string };
export type SpaceClosePreview = { ready: boolean; token?: string; expires_at?: string; agents: SpaceCloseAgent[]; workspace?: SpaceCloseWorkspace };
export type SpaceCloseDone = { agents: SpaceCloseAgent[]; workspace?: SpaceCloseWorkspace; undo_token?: string; undo_expires_at?: string };
export type SpaceCloseUndone = { restored: string[]; failed?: { session_id: string; outcome: string; reason?: string }[] };

/** The space's Agents and every other live Agent of its terminal workspace on that computer (a pinned one is listed
 *  apart; the hub refuses a close that leaves one of the workspace's out), as the iPhone's CloseSpaceTarget.of. */
export function closeSpaceTarget(sp: SpaceLike & { name: string }, all: readonly Session[]): SpaceCloseTarget {
  const first = sp.sessions[0];
  // a runtime's space (Paseo's project, a folder) is no terminal host's workspace
  const workspaceId = first?.source_kind ? undefined : first?.workspace_id || first?.space_id || undefined;
  const ids = sp.sessions.filter((s) => !s.assistant).map((s) => s.session_id);
  if (workspaceId) {
    for (const s of all) {
      if (s.machine_id !== sp.machineId || s.assistant || s.state === "offline" || ids.includes(s.session_id)) continue;
      if (s.workspace_id === workspaceId || s.space_id === workspaceId) ids.push(s.session_id);
    }
  }
  return { machineId: sp.machineId, name: sp.name, sessions: ids, ...(workspaceId ? { workspaceId, kind: first?.space_kind } : {}) };
}

const route = (mid: string) => `/machines/${enc(mid)}/spaces/close`;
/** The preview: what happens to each Agent and to the workspace, and the token to close with when nothing is busy. */
export const previewSpaceClose = (t: SpaceCloseTarget) =>
  api<SpaceClosePreview>(route(t.machineId), { method: "POST", json: { preview: true, sessions: t.sessions, ...(t.workspaceId ? { workspace_id: t.workspaceId, kind: t.kind } : {}) } });
/** The close: the hub waits for each Agent's computer and the workspace (up to five minutes). */
export const confirmSpaceClose = (mid: string, token: string) => api<SpaceCloseDone>(route(mid), { method: "POST", json: { token }, timeout: 300_000 });
/** Restores the Agents the close archived (the hub keeps the undo for 10 minutes). */
export const undoSpaceClose = (mid: string, undoToken: string) => api<SpaceCloseUndone>(route(mid), { method: "POST", json: { undo_token: undoToken } });

// The dialog lives in CloseSpaceHost (App), so it outlives the menu that opened it.
const openers = new Set<(t: SpaceCloseTarget) => void>();
export function openCloseSpace(t: SpaceCloseTarget) {
  openers.forEach((l) => l(t));
}
export function onOpenCloseSpace(l: (t: SpaceCloseTarget) => void) {
  openers.add(l);
  return () => { openers.delete(l); };
}
