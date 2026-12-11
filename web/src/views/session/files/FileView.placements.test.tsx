// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";

const placementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  narrow: false,
  features: [] as string[],
}));

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
}));

vi.mock("../../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../../lib/viewport")>()),
  useMedia: () => placementsState.narrow,
}));

vi.mock("../../../lib/store", async (original) => {
  const real = await original<typeof import("../../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) => sel({ ...s, features: placementsState.features })),
  };
});

import { initI18n, t } from "../../../i18n";
import { setToken } from "../../../lib/api";
import type { FileContent } from "../../../lib/files";
import { FILE_WRITE_FEATURE } from "../../../lib/file-ops";
import { resetReviewsUnreadForTest } from "../../../sharing/review-unread";
import { FileView } from "./FileView";
import {
  FILE_EDIT,
  FILE_PREVIEW_HISTORY,
  FILE_PREVIEW_RELOAD,
  FILE_PREVIEW_TOOLBAR_REGION,
  FILE_PUBLISH_REVIEW,
  FILE_REVIEW_COMMENTS,
  FILE_VIEW_MODE,
  projectFilePreviewToolbar,
} from "./file-preview-toolbar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const defaultRecommendationBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(FILE_PREVIEW_TOOLBAR_REGION),
  entries: [
    webEntry(FILE_VIEW_MODE, "pinned"),
    webEntry(FILE_EDIT, "pinned"),
    webEntry(FILE_REVIEW_COMMENTS, "pinned"),
    webEntry(FILE_PUBLISH_REVIEW, "more"),
    webEntry(FILE_PREVIEW_RELOAD, "more"),
    webEntry(FILE_PREVIEW_HISTORY, "more"),
  ],
};

function makeSnapshot(overrides: UIPlacementBucket[] = [], baseline: UIPlacementBucket[] = [defaultRecommendationBucket]): PublicPlacements {
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [defaultRecommendationBucket],
    },
  };
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

describe("projectFilePreviewToolbar", () => {
  it("falls back to bundled defaults when snapshot or region bucket is absent", () => {
    const bundled = projectFilePreviewToolbar(undefined, "regular");
    expect(bundled.pinned).toEqual([FILE_VIEW_MODE, FILE_EDIT, FILE_REVIEW_COMMENTS, FILE_PUBLISH_REVIEW]);
    expect(bundled.more).toEqual([]);
    expect(bundled.hidden.has(FILE_PREVIEW_RELOAD)).toBe(true);
    expect(bundled.hidden.has(FILE_PREVIEW_HISTORY)).toBe(true);

    const noBucket = projectFilePreviewToolbar(makeSnapshot([], []), "regular");
    expect(noBucket.pinned).toEqual(bundled.pinned);
    expect(noBucket.more).toEqual([]);
  });

  it("projects the server recommendation defaults and applies Option A per-client scopes, reordering, hiding, and limit", () => {
    const rec = projectFilePreviewToolbar(makeSnapshot(), "regular");
    expect(rec.pinned).toEqual([FILE_VIEW_MODE, FILE_EDIT, FILE_REVIEW_COMMENTS]);
    expect(rec.more).toEqual([FILE_PUBLISH_REVIEW, FILE_PREVIEW_RELOAD, FILE_PREVIEW_HISTORY]);
    expect(rec.hidden.size).toBe(0);

    const snapshot = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(FILE_PREVIEW_TOOLBAR_REGION),
        order: [uIPlacementID(FILE_EDIT), uIPlacementID(FILE_VIEW_MODE)],
        limit: 2,
        entries: [
          { id: uIPlacementID(FILE_PREVIEW_RELOAD), visibility: "pinned" },
          { id: uIPlacementID(FILE_PUBLISH_REVIEW), visibility: "hidden" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(FILE_PREVIEW_TOOLBAR_REGION),
        entries: [
          { id: uIPlacementID(FILE_EDIT), visibility: "hidden" },
          { id: uIPlacementID(FILE_PREVIEW_HISTORY), visibility: "pinned" },
        ],
      },
    ]);

    const regular = projectFilePreviewToolbar(snapshot, "regular");
    expect(regular.pinned).toEqual([FILE_EDIT, FILE_VIEW_MODE]);
    // Review comments and reload spill from pinned past Limit 2 into More ahead of preview-history.
    expect(regular.more).toEqual([FILE_REVIEW_COMMENTS, FILE_PREVIEW_RELOAD, FILE_PREVIEW_HISTORY]);
    expect(regular.hidden.has(FILE_PUBLISH_REVIEW)).toBe(true);

    const compact = projectFilePreviewToolbar(snapshot, "compact");
    expect(compact.pinned).toEqual([FILE_VIEW_MODE, FILE_REVIEW_COMMENTS, FILE_PREVIEW_HISTORY]);
    expect(compact.more).toEqual([FILE_PUBLISH_REVIEW, FILE_PREVIEW_RELOAD]);
    expect(compact.hidden.has(FILE_EDIT)).toBe(true);
  });
});

describe("FileView runtime placement wiring", () => {
  let host: HTMLDivElement;
  let root: Root;
  let fileFetchCount = 0;

  const mdPath = "/work/notes/plan.md";
  const mdFile: FileContent = {
    path: mdPath,
    name: "plan.md",
    size: 20,
    mime: "text/markdown",
    text: "# Release Plan\n\nHi\n",
    next: 0,
    revision: "r1",
    truncated: false,
    is_dir: false,
  };

  beforeEach(async () => {
    await initI18n("en");
    setToken("synthetic-token");
    placementsState.value = undefined;
    placementsState.narrow = false;
    placementsState.features = [FILE_WRITE_FEATURE];
    fileFetchCount = 0;
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof fetch>(async (input) => {
        const u = new URL(String(input), "https://hub.invalid");
        if (u.pathname === "/api/v1/machines/m1/file") {
          fileFetchCount += 1;
          return new Response(JSON.stringify(mdFile), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        return new Response(JSON.stringify({ reviews: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    setToken("");
    placementsState.value = undefined;
    placementsState.narrow = false;
    resetReviewsUnreadForTest();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("tucks default More items into the overflow menu and invokes reload and history actions", async () => {
    placementsState.value = makeSnapshot();
    const onShowHistory = vi.fn();
    await act(async () => {
      root.render(
        <FileView mid="m1" sid="s1" path={mdPath} cwd="/work" onClose={() => {}} onOpenPath={() => {}} onShowHistory={onShowHistory} />,
      );
    });
    await flush();

    // Pinned items appear directly in the toolbar.
    expect(host.querySelector(`[data-ui-placement="${FILE_VIEW_MODE}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${FILE_EDIT}"]`)).not.toBeNull();
    // Default More items are tucked into ⋯, not directly in the toolbar.
    expect(host.querySelector(`[data-ui-placement="${FILE_PUBLISH_REVIEW}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${FILE_PREVIEW_RELOAD}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${FILE_PREVIEW_HISTORY}"]`)).toBeNull();

    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("session-files-fileview.more_actions")}"]`);
    expect(moreBtn).not.toBeNull();
    await act(async () => moreBtn!.click());

    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent ?? "");
    expect(menuItems.some((txt) => txt.includes(t("review-sharing.action")))).toBe(true);
    expect(menuItems.some((txt) => txt.includes(t("session-files-fileview.reload")))).toBe(true);
    expect(menuItems.some((txt) => txt.includes(t("session-files-fileview.file_history")))).toBe(true);

    const beforeReload = fileFetchCount;
    const reloadItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes(t("session-files-fileview.reload")),
    )!;
    await act(async () => reloadItem.click());
    await flush();
    expect(fileFetchCount).toBeGreaterThan(beforeReload);

    const moreBtnAfterReload = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("session-files-fileview.more_actions")}"]`)!;
    await act(async () => moreBtnAfterReload.click());
    const historyItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes(t("session-files-fileview.file_history")),
    )!;
    await act(async () => historyItem.click());
    expect(onShowHistory).toHaveBeenCalledOnce();
  });

  it("reorders, pins, and hides toolbar controls per web:regular / web:compact scope", async () => {
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(FILE_PREVIEW_TOOLBAR_REGION),
        order: [uIPlacementID(FILE_PREVIEW_RELOAD), uIPlacementID(FILE_EDIT), uIPlacementID(FILE_VIEW_MODE)],
        entries: [
          { id: uIPlacementID(FILE_PREVIEW_RELOAD), visibility: "pinned" },
          { id: uIPlacementID(FILE_PUBLISH_REVIEW), visibility: "hidden" },
          { id: uIPlacementID(FILE_PREVIEW_HISTORY), visibility: "hidden" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(FILE_PREVIEW_TOOLBAR_REGION),
        entries: [
          { id: uIPlacementID(FILE_VIEW_MODE), visibility: "hidden" },
          { id: uIPlacementID(FILE_PREVIEW_HISTORY), visibility: "pinned" },
        ],
      },
    ]);

    await act(async () => {
      root.render(
        <FileView mid="m1" sid="s1" path={mdPath} cwd="/work" onClose={() => {}} onOpenPath={() => {}} onShowHistory={() => {}} />,
      );
    });
    await flush();

    const regularIds = [...host.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(regularIds).toEqual([FILE_PREVIEW_RELOAD, FILE_EDIT, FILE_VIEW_MODE]);
    // All More items were hidden or pinned, so no forced ⋯ button appears when everything fits.
    expect(host.querySelector(`button[aria-label="${t("session-files-fileview.more_actions")}"]`)).toBeNull();

    placementsState.narrow = true;
    await act(async () => {
      root.render(
        <FileView mid="m1" sid="s1" path={mdPath} cwd="/work" onClose={() => {}} onOpenPath={() => {}} onShowHistory={() => {}} />,
      );
    });
    await flush();

    const compactIds = [...host.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(compactIds).toEqual([FILE_EDIT, FILE_PREVIEW_HISTORY]);
  });
});
