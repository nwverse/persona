// Pure runtime projection for `core/files.preview-toolbar` (#28869 Phase 3-a3).
// Reconciles the six server-recommended file preview toolbar entries against `usePublicUIPlacements`
// under Option A per-client scopes (`web:regular` / `web:compact`) with zero-disturbance bundled fallback.
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";

export const FILE_PREVIEW_TOOLBAR_REGION = "core/files.preview-toolbar" satisfies WebUIPlacementRegionID;

export const FILE_VIEW_MODE = "core/files.view-mode" satisfies WebUIPlacementEntryID;
export const FILE_EDIT = "core/files.edit" satisfies WebUIPlacementEntryID;
export const FILE_REVIEW_COMMENTS = "core/files.review-comments" satisfies WebUIPlacementEntryID;
export const FILE_PUBLISH_REVIEW = "core/files.publish-review" satisfies WebUIPlacementEntryID;
export const FILE_PREVIEW_RELOAD = "core/files.preview-reload" satisfies WebUIPlacementEntryID;
export const FILE_PREVIEW_HISTORY = "core/files.preview-history" satisfies WebUIPlacementEntryID;

export const filePreviewToolbarPlacementBinding = {
  region: FILE_PREVIEW_TOOLBAR_REGION,
  entries: {
    [FILE_VIEW_MODE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FILE_EDIT]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FILE_REVIEW_COMMENTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FILE_PUBLISH_REVIEW]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_PREVIEW_RELOAD]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_PREVIEW_HISTORY]: { defaultVisibility: "more" as UIPlacementVisibility },
  },
} as const;

export type FilePreviewToolbarEntryID = keyof typeof filePreviewToolbarPlacementBinding.entries;

const KNOWN_ENTRIES = new Set<string>(Object.keys(filePreviewToolbarPlacementBinding.entries));

const BUNDLED_PINNED: readonly FilePreviewToolbarEntryID[] = [
  FILE_VIEW_MODE,
  FILE_EDIT,
  FILE_REVIEW_COMMENTS,
  FILE_PUBLISH_REVIEW,
];

const BUNDLED_HIDDEN: ReadonlySet<FilePreviewToolbarEntryID> = new Set([
  FILE_PREVIEW_RELOAD,
  FILE_PREVIEW_HISTORY,
]);

export interface ProjectedFilePreviewToolbar {
  /** Governed toolbar entries shown directly in the header, in projected order. */
  pinned: readonly FilePreviewToolbarEntryID[];
  /** Governed toolbar entries tucked into the header overflow (`⋯`) menu, in projected order. */
  more: readonly FilePreviewToolbarEntryID[];
  /** Governed toolbar entries hidden from both toolbar and overflow menu. */
  hidden: ReadonlySet<FilePreviewToolbarEntryID>;
  /** Effective exposure cap when provided by the layout bucket. */
  limit?: number;
}

/** Project `core/files.preview-toolbar` for the active Web form factor, falling back to bundled defaults before Hub data arrives. */
export function projectFilePreviewToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedFilePreviewToolbar {
  if (!placements) {
    return { pinned: BUNDLED_PINNED, more: [], hidden: BUNDLED_HIDDEN };
  }
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === FILE_PREVIEW_TOOLBAR_REGION);
  if (!bucket) {
    return { pinned: BUNDLED_PINNED, more: [], hidden: BUNDLED_HIDDEN };
  }

  const rawPinned: FilePreviewToolbarEntryID[] = [];
  const rawMore: FilePreviewToolbarEntryID[] = [];
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !KNOWN_ENTRIES.has(entry.id)) continue;
    const id = entry.id as FilePreviewToolbarEntryID;
    if (entry.visibility === "pinned") rawPinned.push(id);
    else if (entry.visibility === "more") rawMore.push(id);
  }

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const pinned = cap !== undefined ? rawPinned.slice(0, cap) : rawPinned;
  const spilled = cap !== undefined ? rawPinned.slice(cap) : [];
  const more = [...spilled, ...rawMore];

  const active = new Set<FilePreviewToolbarEntryID>([...pinned, ...more]);
  const hidden = new Set<FilePreviewToolbarEntryID>();
  for (const id of Object.keys(filePreviewToolbarPlacementBinding.entries) as FilePreviewToolbarEntryID[]) {
    if (!active.has(id)) hidden.add(id);
  }

  return { pinned, more, hidden, limit: bucket.limit };
}
