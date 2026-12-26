// The features built into Persona that move to their marketplace package only once the owner confirms
// (docs/extensions/extensions.md "Built-ins moving to the marketplace"). The hub decides which ones wait, why, and
// which ones a newer Persona leaves out; this reads that answer and confirms through the marketplace's own preview and
// upgrade routes.
import { t } from "../i18n";
import { errorText } from "./api";
import { extRoot } from "./extension-api";
import { listMarkets, previewFromMarket, refreshMarket, upgradePreview } from "./extension-market";
import type { ExtensionPermission } from "./extensions";
import type { ScopedAssistantClient } from "./scoped-assistant-api";

/** One feature in the list (Go extmgr.handoffReviewLine). */
export interface HandoffReviewItem {
  id: string;
  name: string;
  reason: "not_saved" | "needs_permission" | (string & {});
  /** Its package can be confirmed now; otherwise `detail` says why not, and the feature keeps working. */
  ready: boolean;
  detail?: string;
  market?: string;
  version?: string;
  /** What the owner agrees to: the preview must still have it. */
  permissions_digest?: string;
  permissions?: ExtensionPermission[];
  added_permissions?: ExtensionPermission[];
}

/** A feature in use that the newer Persona no longer carries (Go extmgr.pausedBuiltin). */
export interface PausedFeature {
  id: string;
  name: string;
}

interface UpgradesAnswer {
  handoff_review?: HandoffReviewItem[];
  pauses?: PausedFeature[];
}

/** The features waiting for the owner; none from a hub that does not list them. Reading changes nothing. */
export const readHandoffReview = (client: ScopedAssistantClient): Promise<HandoffReviewItem[]> =>
  client.read<UpgradesAnswer>(`${extRoot()}/-/upgrades`, { fresh: true }).then((r) => r?.handoff_review ?? []);

/** How long starting an update waits for the reminder: it never holds the update back. */
export const PAUSES_WAIT_MS = 3000;

/**
 * The features in use that stop when Persona updates to a release carrying only `carried`. None when the release does
 * not say, or when the hub does not answer in time: this is a reminder, not a gate.
 */
export async function pausedByUpdate(carried: readonly string[] | undefined, client: ScopedAssistantClient): Promise<PausedFeature[]> {
  if (!carried) return [];
  try {
    const query = new URLSearchParams({ carried: carried.join(",") });
    const answer = await client.read<UpgradesAnswer>(`${extRoot()}/-/upgrades?${query}`, { timeout: PAUSES_WAIT_MS });
    return answer?.pauses ?? [];
  } catch {
    return [];
  }
}

/** Reads the official marketplace again, for features it could not offer. */
export async function rereadOfficialMarket(client: ScopedAssistantClient): Promise<void> {
  const official = (await listMarkets(client)).find((m) => m.official);
  if (official) await refreshMarket(official.id, client);
}

export type HandoffResult = { state: "working" } | { state: "done" } | { state: "failed"; why: string };

/**
 * Installs what the owner confirmed, one after another. Each is previewed first and installed only when its preview is
 * the one that was shown: the same extension, taking over the built-in, with the same permissions, bringing nothing
 * else. One that fails leaves its feature as it was and does not stop the others. Resolves to whether all went in.
 */
export async function confirmHandoffs(
  items: readonly HandoffReviewItem[],
  managerId: string,
  onResult: (id: string, result: HandoffResult) => void,
): Promise<boolean> {
  let all = true;
  for (const item of items) {
    if (!item.ready || !item.market || !item.permissions_digest) continue;
    onResult(item.id, { state: "working" });
    try {
      const pv = await previewFromMarket(item.market, item.id, managerId);
      if (!pv.upgrade || pv.rename_from || pv.manifest.id !== item.id || pv.permissions_digest !== item.permissions_digest) {
        throw new Error(t("settings-handoffreview.changed"));
      }
      if (pv.bundle?.length || pv.unresolved?.length) throw new Error(t("settings-handoffreview.brings_others"));
      await upgradePreview(item.id, pv, managerId);
      onResult(item.id, { state: "done" });
    } catch (e) {
      all = false;
      onResult(item.id, { state: "failed", why: errorText(e) });
    }
  }
  return all;
}
