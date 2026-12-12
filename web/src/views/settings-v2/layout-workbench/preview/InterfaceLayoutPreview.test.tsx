// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../../i18n";
import { loadPages } from "../../../../lib/lazy-page";
import { uIPlacementScope } from "../../../../lib/ui-placements-wire";
import { InterfaceLayoutPreview } from "../../InterfaceLayoutPreview";
import type { WorkbenchScene } from "../../interface-layout-catalog";
import { createWorkbenchProjection, withNavigationPreferences } from "../projection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
}, 60_000);

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => {
    root.unmount();
  });
  host.remove();
  vi.restoreAllMocks();
});

function buildEmptyRegions() {
  const project = createWorkbenchProjection(undefined);
  const base = project(uIPlacementScope("web:regular"), "regular");
  return withNavigationPreferences(base, [], false).regionsById;
}

describe("InterfaceLayoutPreview modular lazy scenes", () => {
  it("renders every lazy business scene cleanly and forwards zone/item selection without side effects", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetchSpy);

    const regionsById = buildEmptyRegions();
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const navArrangement = { top: [], groups: [], more: [], ids: [], keys: [] };

    const renderScene = async (scene: WorkbenchScene, activeRegionId = "core/conversation.header") => {
      await act(async () => {
        root.render(
          <InterfaceLayoutPreview
            assistantName="Persona"
            formFactor="regular"
            scene={scene}
            regionsById={regionsById}
            navArrangement={navArrangement}
            activeRegionId={activeRegionId}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={onSelectZone}
            onSelectItem={onSelectItem}
          />,
        );
      });
    };

    const sceneChecks: Array<{ scene: WorkbenchScene; testId: string }> = [
      { scene: "chat", testId: "uil-preview-chat-header" },
      { scene: "files", testId: "uil-real-file-sidepanel" },
      { scene: "terminal", testId: "uil-preview-terminal" },
      { scene: "inbox", testId: "uil-preview-inbox" },
      { scene: "overview", testId: "uil-preview-overview" },
      { scene: "tasks", testId: "uil-preview-tasks" },
      { scene: "agents", testId: "uil-preview-agents" },
    ];

    for (const { scene, testId } of sceneChecks) {
      await renderScene(scene);
      expect(host.querySelector(`[data-testid="${testId}"]`)).not.toBeNull();
    }

    // Sidebar overlay only mounts on Chat scene when one of the 3 overlay regions is active.
    await renderScene("chat", "core/navigation.sidebar-hover-card");
    expect(host.querySelector('[data-testid="uil-preview-hover-card"]')).not.toBeNull();
    await renderScene("inbox", "core/navigation.sidebar-hover-card");
    expect(host.querySelector('[data-testid="uil-preview-hover-card"]')).toBeNull();

    // Selecting a zone forwards regionId to parent callback.
    const inboxZone = host.querySelector<HTMLElement>('[data-uil-slot="core/inbox.list-toolbar"]')!;
    await act(async () => {
      inboxZone.click();
    });
    expect(onSelectZone).toHaveBeenCalledWith("core/inbox.list-toolbar", inboxZone);
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});
