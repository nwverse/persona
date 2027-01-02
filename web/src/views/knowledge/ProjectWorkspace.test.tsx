// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { refreshAssistant, reset as resetStore } from "../../lib/store";
import { hasProjectDesks, projectDesks, ProjectWorkspace, useProjectDesks } from "./ProjectWorkspace";
import { briefLines, materialGroups } from "./project-materials";
import { projectWorkspaceSource } from "../../lib/labs-project-workspace";
import { CONFIGURATION_VERSION } from "../../lib/configuration/contract";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const storageKey = "persona.labs.project_workspace";

describe("Project workspace pilot", () => {
  const desk = { name: "Lake train", direction_id: "test-01", project: "travel", folder: "trips/directions/rail" };
  it("keeps multiple directions scoped to the exact project slug and ignores unrelated entries", () => {
    const second = { ...desk, name: "Walks", direction_id: "test-02", folder: "trips/directions/walk" };
    const index = JSON.stringify([desk, { ...desk, project: "other" }, second]);
    expect(projectDesks(index, "travel")).toEqual([desk, second]);
    expect(projectDesks(index, "renamed")).toEqual([]);
  });
  it("does not treat arbitrary paths or missing identities as workspaces", () => {
    const bad = [null, { ...desk, direction_id: "" }, ...["..", "file://", "/trips/directions/lake", "trips/directions/..", "trips/directions/lake/file"].map((folder) => ({ ...desk, folder }))];
    expect(projectDesks(JSON.stringify(bad), "travel")).toEqual([]);
  });
  it("defaults off with no stored choice and honors an explicit opt-in", async () => {
    localStorage.removeItem(storageKey);
    expect(await projectWorkspaceSource.read()).toMatchObject({
      values: { project_workspace: false },
      groups: [{ fields: [{ id: "project_workspace", default: false }] }],
    });
    localStorage.setItem(storageKey, "1");
    expect(await projectWorkspaceSource.read()).toMatchObject({ values: { project_workspace: true } });
    localStorage.removeItem(storageKey);
  });
  it("flips the choice through the settings source and reset returns to the off default", async () => {
    localStorage.removeItem(storageKey);
    const read = () => projectWorkspaceSource.read() as Promise<{ revision: string; values: Record<string, unknown> }>;

    let doc = await read();
    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      changes: { project_workspace: true },
    });
    expect(localStorage.getItem(storageKey)).toBe("1");
    doc = await read();
    expect(doc.values.project_workspace).toBe(true);

    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      changes: { project_workspace: false },
    });
    expect(localStorage.getItem(storageKey)).toBe("0");
    doc = await read();
    expect(doc.values.project_workspace).toBe(false);

    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      reset: ["project_workspace"],
    });
    expect(localStorage.getItem(storageKey)).toBeNull();
    doc = await read();
    expect(doc.values.project_workspace).toBe(false);
  });
  it("refuses an update whose revision is stale", async () => {
    localStorage.removeItem(storageKey);
    await expect(projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: "stale",
      changes: { project_workspace: true },
    })).rejects.toMatchObject({ code: "configuration_conflict" });
    expect(localStorage.getItem(storageKey)).toBeNull();
  });
  it("reports active workspace desks only after loading completes with a valid root and at least one desk", () => {
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: false })).toBe(true);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: "" })).toBe(true);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: true })).toBe(false);
    expect(hasProjectDesks({ desks: [], mid: "mac", cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: undefined, mid: "mac", cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: [desk], mid: undefined, cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: undefined, loading: false })).toBe(false);
  });
});

describe("Project reading and browsing", () => {
  it("separates a short overview from links and keeps decision order", () => {
    expect(briefLines("# Goal\n\n**Planning** a walk\n[Files](./FILES.md)", false)).toEqual(["Planning a walk"]);
    expect(briefLines("## Decisions\nBackground\n- Walk\n- Take the train\n- Pack", true)).toEqual(["Walk", "Take the train"]);
  });
  it("only lists local snapshot links in named groups", () => {
    const groups = materialGroups("## Plans\n- [Plan](./topics/design/files/路线.md) · 2026-12-26\n## Proof\n- [Test](./topics/proof/files/v2.png)\n- [Other](../shared.md)\n- [Bad](./topics/x/files/../key)\n- [Web](https://example.com/)\n- [Bad](./topics/../files/secret)");
    expect(groups.map(({ name, files }) => [name, files.length])).toEqual([["Plans", 1], ["Proof", 1]]);
    expect(groups[0].files[0]).toMatchObject({ date: "2026-12-26", type: "MD", title: "Plan" });
    expect(materialGroups("unknown")).toEqual([]);
  });
});

describe("ProjectWorkspace missing index and error states", () => {
  const auth = {
    token: "synthetic-owner-a",
    tokenOwner: "owner-a",
    headers: { [MANAGER_HEADER]: "assistant" },
  };
  const jsonResponse = (value: unknown, status = 200) =>
    new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
  const flush = async (rounds = 8) => {
    for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
  };

  let host: HTMLDivElement;
  let root: Root;
  let latestWorkspace: ReturnType<typeof useProjectDesks>;

  const alwaysCurrent = () => true;

  function Harness({ expanded }: { expanded: boolean }) {
    latestWorkspace = useProjectDesks("travel", auth, alwaysCurrent);
    return <ProjectWorkspace workspace={latestWorkspace} expanded={expanded} current={alwaysCurrent} />;
  }

  async function mountWithIndexResponse(respond: () => Promise<Response>, expanded = true) {
    const fetchMock = vi.fn((url: string) => {
      const u = String(url);
      if (u.endsWith("/assistant")) {
        return Promise.resolve(jsonResponse({
          machine_id: "hub-mac",
          cwd: "/assistant",
          manager: "assistant",
          conversations: [],
        }));
      }
      if (u.includes("workspaces%2Fprojects.json") || u.includes("workspaces/projects.json")) {
        return respond();
      }
      return Promise.resolve(jsonResponse({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    await refreshAssistant();
    act(() => root.render(<Harness expanded={expanded} />));
    await flush();
    return fetchMock;
  }

  beforeEach(async () => {
    await initI18n("en");
    localStorage.clear();
    resetStore();
    resetManagerChoice();
    setToken(auth.token);
    setRosterDefault("assistant");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    resetStore();
    resetManagerChoice();
    vi.unstubAllGlobals();
  });

  it("maps a node 404 not_found with detail for missing workspaces/projects.json to the empty workspace state", async () => {
    await mountWithIndexResponse(() => Promise.resolve(jsonResponse({
      code: "not_found",
      error: "Not found",
      detail: "lstat /assistant/workspaces/projects.json: no such file or directory",
      retryable: false,
    }, 404)), true);

    expect(latestWorkspace.loading).toBe(false);
    expect(latestWorkspace.desks).toEqual([]);
    expect(hasProjectDesks(latestWorkspace)).toBe(false);
    expect(host.textContent).toContain(t("knowledge-kbdetail.no_workspace"));
    expect(host.textContent).not.toContain(t("knowledge-kbdetail.unavailable"));
    expect(host.textContent).not.toContain(t("knowledge-kbdetail.retry"));

    // Overview stays hidden when there are no desks.
    act(() => root.render(<Harness expanded={false} />));
    await flush(2);
    expect(host.textContent).toBe("");
  });

  it("keeps unknown-machine 404 without node detail as unavailable with retry", async () => {
    await mountWithIndexResponse(() => Promise.resolve(jsonResponse({
      code: "not_found",
      error: "This computer does not exist.",
      retryable: false,
    }, 404)), true);

    expect(latestWorkspace.loading).toBe(false);
    expect(latestWorkspace.desks).toBeUndefined();
    expect(host.textContent).toContain(t("knowledge-kbdetail.unavailable"));
    expect(host.textContent).toContain(t("knowledge-kbdetail.retry"));
    expect(host.textContent).not.toContain(t("knowledge-kbdetail.no_workspace"));
  });

  it("preserves unavailable with retry for offline, 500, network, and malformed JSON failures", async () => {
    const cases: Array<{ name: string; respond: () => Promise<Response> }> = [
      {
        name: "machine offline",
        respond: () => Promise.resolve(jsonResponse({
          code: "node_unreachable",
          error: "Computer is offline",
          retryable: true,
          delivered: "none",
        }, 503)),
      },
      {
        name: "server 500",
        respond: () => Promise.resolve(jsonResponse({
          code: "internal",
          error: "internal error",
        }, 500)),
      },
      {
        name: "network error",
        respond: () => Promise.reject(new TypeError("Failed to fetch")),
      },
      {
        name: "malformed JSON",
        respond: () => Promise.resolve(jsonResponse({ text: "{invalid-json" }, 200)),
      },
    ];

    for (const tc of cases) {
      await act(async () => root.unmount());
      root = createRoot(host);
      resetStore();
      const fetchMock = await mountWithIndexResponse(tc.respond, true);

      expect(latestWorkspace.loading, tc.name).toBe(false);
      expect(latestWorkspace.desks, tc.name).toBeUndefined();
      expect(host.textContent, tc.name).toContain(t("knowledge-kbdetail.unavailable"));
      expect(host.textContent, tc.name).toContain(t("knowledge-kbdetail.retry"));
      expect(host.textContent, tc.name).not.toContain(t("knowledge-kbdetail.no_workspace"));

      const callsBefore = fetchMock.mock.calls.length;
      const retryButton = [...host.querySelectorAll<HTMLButtonElement>("button")]
        .find((b) => b.textContent?.includes(t("knowledge-kbdetail.retry")));
      expect(retryButton, tc.name).toBeDefined();
      await act(async () => retryButton!.click());
      await flush();
      expect(fetchMock.mock.calls.length, tc.name).toBeGreaterThan(callsBefore);
    }
  });
});
