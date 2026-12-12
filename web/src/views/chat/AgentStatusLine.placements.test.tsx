// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const statusPlacementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  narrow: false,
}));

vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => statusPlacementsState.value,
  publicPlacementsSnapshot: () => statusPlacementsState.value,
}));

vi.mock("../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../lib/viewport")>()),
  useMedia: () => statusPlacementsState.narrow,
}));

import * as api from "../../lib/api";
import { openFirstScreenGate } from "../../lib/first-screen-gate";
import type { Session } from "../../lib/types";
import { AgentStatusLine } from "./AgentStatusLine";
import { COMPOSER_ACTIONS_REGION } from "./composer-actions-placements";
import {
  COMPOSER_STATUS_BAR_REGION,
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
  DEFAULT_COMPOSER_STATUS_BAR,
  projectComposerStatusBar,
} from "./composer-status-bar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };

function webEntry(id: string, visibility: UIPlacementVisibility): UIPlacementEntry {
  return { id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } };
}

function makeStatusSnapshot(opts: {
  statusOverrides?: UIPlacementEntry[];
  statusOrder?: string[];
  contextMeterVis?: UIPlacementVisibility;
} = {}): PublicPlacements {
  const statusRegion = uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION);
  const statusEntries = [
    webEntry(COMPOSER_STATUS_SOURCE, "pinned"),
    webEntry(COMPOSER_STATUS_WORKSPACE, "pinned"),
    webEntry(COMPOSER_STATUS_QUOTA, "pinned"),
  ];
  const composerEntries = [
    webEntry("core/composer.open-attachments", "pinned"),
    webEntry("core/composer.model", "pinned"),
    webEntry("module/voice/dictation", "pinned"),
    webEntry("core/composer.context-meter", "pinned"),
    webEntry("core/composer.permission-mode", "pinned"),
  ];
  const overrides: UIPlacementBucket[] = [];
  if (opts.statusOverrides?.length || opts.statusOrder?.length) {
    overrides.push({
      scope: uIPlacementScope("web:regular"),
      region_id: statusRegion,
      entries: opts.statusOverrides,
      order: opts.statusOrder?.map(uIPlacementID),
    });
  }
  if (opts.contextMeterVis) {
    overrides.push({
      scope: uIPlacementScope("web:regular"),
      region_id: COMPOSER_ACTIONS_REGION,
      entries: [{ id: uIPlacementID("core/composer.context-meter"), visibility: opts.contextMeterVis }],
    });
  }
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-status-1"),
      baseline: [
        { scope: uIPlacementScope("global"), region_id: statusRegion, entries: statusEntries },
        { scope: uIPlacementScope("global"), region_id: COMPOSER_ACTIONS_REGION, entries: composerEntries },
      ],
      overrides,
    },
    recommendation: {
      digest: "digest-status",
      baseline: [
        { scope: uIPlacementScope("global"), region_id: statusRegion, entries: statusEntries },
        { scope: uIPlacementScope("global"), region_id: COMPOSER_ACTIONS_REGION, entries: composerEntries },
      ],
    },
  };
}

const sampleSession: Session = {
  machine_id: "m1",
  session_id: "s1",
  title: "Example",
  cwd: "/work/persona",
  repo_root: "/work/persona",
  worktree: "/work/persona",
  branch: "main",
  status: "idle",
  agent: "codex",
  source_kind: "codex_app_server",
  context_tokens: 16_000,
  context_window: 128_000,
};

describe("core/composer.status-bar placements (#28869 Phase 8-2)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    openFirstScreenGate();
    statusPlacementsState.value = undefined;
    statusPlacementsState.narrow = false;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(api, "api").mockResolvedValue({
      accounts: [
        {
          id: "codex",
          provider: "codex",
          name: "Codex",
          sampled_at: new Date().toISOString(),
          windows: [{ label: "5h", window_minutes: 300, used_percent: 12 }],
        },
      ],
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.restoreAllMocks();
  });

  it("defaults all 3 status-bar entries to pinned when unadopted", () => {
    expect(projectComposerStatusBar(undefined, "regular")).toEqual(DEFAULT_COMPOSER_STATUS_BAR);
  });

  it("hides individual status items and returns null cleanly when all visible items are hidden", async () => {
    // 1. All visible by default.
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_WORKSPACE}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_QUOTA}"]`)).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/composer.context-meter"]')).not.toBeNull();

    // 2. Hide workspace and quota; context meter remains visible.
    statusPlacementsState.value = makeStatusSnapshot({
      statusOverrides: [
        { id: uIPlacementID(COMPOSER_STATUS_WORKSPACE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_QUOTA), visibility: "hidden" },
      ],
    });
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_WORKSPACE}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${COMPOSER_STATUS_QUOTA}"]`)).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/composer.context-meter"]')).not.toBeNull();

    // 3. Hide all 3 status items AND context-meter (no externalTrigger) -> returns null cleanly!
    statusPlacementsState.value = makeStatusSnapshot({
      statusOverrides: [
        { id: uIPlacementID(COMPOSER_STATUS_SOURCE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_WORKSPACE), visibility: "hidden" },
        { id: uIPlacementID(COMPOSER_STATUS_QUOTA), visibility: "hidden" },
      ],
      contextMeterVis: "hidden",
    });
    await act(async () => {
      root.render(<AgentStatusLine session={sampleSession} showSource />);
    });
    expect(host.querySelector("[data-composer-usage]")).toBeNull();
    expect(host.innerHTML).toBe("");

    // 4. With externalTrigger active, the host-protected notice still renders even when all status items are hidden.
    await act(async () => {
      root.render(
        <AgentStatusLine session={{ ...sampleSession, botmux_external_trigger: true }} showSource />,
      );
    });
    expect(host.querySelector('[data-testid="botmux-external-trigger-note"]')).not.toBeNull();
  });
});
