import { ApiError, enc } from "./api";
import { BUILTIN_MANAGER } from "./manager-choice";
import type { ManagerList } from "./managers";
import type { ScopedAssistantClient } from "./scoped-assistant-api";
import type { ExtensionTrust } from "./tracks";

const path = "/assistant/extension-trust";
export type ScopedExtensionTrust = ExtensionTrust & { revision?: string };

/** The owning assistant's advertised capability is independent of the Settings layout selected in Labs. */
export function extensionInfoAccessMode(roster: ManagerList | null, managerId: string): "scoped" | "legacy" | undefined {
  const manager = roster?.managers.find((m) => m.id === managerId);
  if (manager?.extension_info_access_scoped === true) return "scoped";
  if (managerId === (roster?.default ?? BUILTIN_MANAGER)) return "legacy";
}

function trustRow(value: unknown): value is ScopedExtensionTrust {
  const row = value as Partial<ScopedExtensionTrust> | null;
  return !!row && typeof row.extension === "string" && (row.trust === "owner" || row.trust === "third_party") &&
    (row.categories == null || Array.isArray(row.categories) && row.categories.every((c) => typeof c === "string"));
}

function revisionOf(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 ? value : undefined;
}

export async function readScopedExtensionTrust(client: ScopedAssistantClient, id: string): Promise<ScopedExtensionTrust | null> {
  const result = await client.request<{ items?: ScopedExtensionTrust[]; default_revision?: string }>(path);
  const items = result?.items;
  if (!Array.isArray(items) || !items.every(trustRow)) return null;
  const row = items.find(({ extension }) => extension === id);
  const defaultRevision = revisionOf(result.default_revision);
  const revision = row ? revisionOf(row.revision) : defaultRevision;
  if (defaultRevision && !revision) return null;
  return {
    trust: row?.trust ?? "third_party",
    categories: row?.categories ?? [],
    revision,
  };
}

export function setScopedExtensionTrust(client: ScopedAssistantClient, id: string, trust: ExtensionTrust, revision?: string): Promise<ScopedExtensionTrust> {
  return client.request<ScopedExtensionTrust>(`${path}/${enc(id)}`, {
    method: "PUT", json: { trust: trust.trust, categories: trust.categories, ...(revision && { expected_revision: revision }) },
  });
}

export function isExtensionTrustConflict(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 409 && error.code === "extension_trust_moved";
}

export function extensionTrustConflictCurrent(error: ApiError, id: string): ScopedExtensionTrust | null {
  const row = error.body.current;
  if (!trustRow(row) || row.extension !== id) return null;
  const revision = revisionOf(row.revision);
  return revision ? { trust: row.trust, categories: row.categories ?? [], revision } : null;
}
