// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import type { AutoFreshSegmentSettings } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";
import { AutoFreshSegmentControl } from "./AutoFreshSegmentControl";

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  patch: Partial<AutoFreshSegmentSettings>;
  settled: boolean;
  resolve: (v: { manager: string; auto_fresh_segment: AutoFreshSegmentSettings }) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const refreshAssistantMock = vi.fn(async () => true);
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (
      _path: string,
      options?: {
        headers?: Record<string, string>;
        json?: { auto_fresh_segment: Partial<AutoFreshSegmentSettings> };
      },
    ) =>
      new Promise<{ manager: string; auto_fresh_segment: AutoFreshSegmentSettings }>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          patch: options?.json?.auto_fresh_segment ?? {},
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

vi.mock("../../lib/store", () => ({
  refreshAssistant: () => refreshAssistantMock(),
}));

const baseSettings: AutoFreshSegmentSettings = {
  enabled: true,
  idle_minutes: 30,
  min_compactions: 3,
  max_items: 1000,
  max_tokens: 0,
  idle_minutes_default: 30,
  min_compactions_default: 3,
  max_items_default: 1000,
  max_tokens_default: 0,
  idle_minutes_min: 1,
  idle_minutes_max: 10080,
  min_compactions_max: 1000,
  max_items_max: 100000,
  max_tokens_max: 10_000_000_000,
};

const mkSettings = (overrides: Partial<AutoFreshSegmentSettings> = {}): AutoFreshSegmentSettings => ({
  ...baseSettings,
  ...overrides,
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const getIdleInput = () => host.querySelector<HTMLInputElement>('input[aria-label="Idle time (minutes)"]');
const getSaveButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Save") ?? null;
const getStatus = () => host.querySelector<HTMLElement>('[role="status"]');
const getAlert = () => host.querySelector<HTMLElement>('[role="alert"]');

const enterIdle = async (text: string) => {
  const input = getIdleInput()!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  refreshAssistantMock.mockClear();
  nextCallId = 1;
  resetManagerChoice();
  setToken("afs-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  await initI18n("zh-Hans");
});

describe("AutoFreshSegmentControl fencing", () => {
  it("blocks same-tick double-clicks and fences PUT responses, drafts, and refreshAssistant across credential-owner switches", async () => {
    await act(async () => setToken("afs-owner-a"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const initial = mkSettings({ enabled: true, idle_minutes: 30 });

    await act(async () => root.render(<AutoFreshSegmentControl manager="mgr-a" value={initial} disabled={false} onSaved={onSaved} />));
    await enterIdle("60");
    expect(getIdleInput()?.value).toBe("60");

    // Same-tick double-click on Save must dispatch only one PUT.
    await act(async () => {
      getSaveButton()!.click();
      getSaveButton()!.click();
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", patch: { idle_minutes: 60 } });
    expect(getSwitch()?.disabled).toBe(true);

    // Switch credential owner on the same manager while putA is in flight.
    await act(async () => setPairedToken("afs-owner-b"));
    expect(getSwitch()?.disabled).toBe(false);
    expect(getIdleInput()?.value).toBe("30");
    expect(getStatus()).toBeNull();

    // Owner B starts editing idle_minutes locally.
    await enterIdle("90");
    expect(getIdleInput()?.value).toBe("90");

    // Late resolution from Owner A must not call onSaved, clear Owner B's draft, or call refreshAssistant.
    await act(async () => putA.resolve({ manager: "mgr-a", auto_fresh_segment: mkSettings({ enabled: true, idle_minutes: 60 }) }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();
    expect(getIdleInput()?.value).toBe("90");
    expect(getStatus()).toBeNull();
  });

  it("delivers same-scope onSaved and refreshAssistant after local unmount while suppressing cross-manager keyed unmounts", async () => {
    await act(async () => setToken("afs-owner-same"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const initial = mkSettings({ enabled: false });

    await act(async () => root.render(<AutoFreshSegmentControl manager="mgr-a" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(1);
    const putSame = calls[0];

    // Local unmount on the SAME (manager, owner) (e.g. closing a collapsible section).
    await act(async () => root.unmount());
    const confirmed = mkSettings({ enabled: true });
    await act(async () => putSame.resolve({ manager: "mgr-a", auto_fresh_segment: confirmed }));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith(confirmed);
    expect(refreshAssistantMock).toHaveBeenCalledTimes(1);

    // Keyed unmount because chosenManager switched to mgr-b must suppress onSaved and refreshAssistant.
    root = createRoot(host);
    onSaved.mockClear();
    refreshAssistantMock.mockClear();
    await act(async () => root.render(<AutoFreshSegmentControl key="mgr-a" manager="mgr-a" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    const putOldMgr = calls[1];
    chooseManager("mgr-b");
    await act(async () => root.render(<AutoFreshSegmentControl key="mgr-b" manager="mgr-b" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => putOldMgr.resolve({ manager: "mgr-a", auto_fresh_segment: confirmed }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();
  });

  it("bounded seeded interleaving property holds across manager/owner switches, double-clicks, and local unmount", async () => {
    const seeds = [29, 59, 89, 113, 157];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["afs-tok-a", "afs-tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitch: 0,
      sameScopeUnmountedOnSaved: 0,
      crossScopeOnSavedBlocked: 0,
      liveWriteSucceeded: 0,
      liveWriteFailed: 0,
      doubleClickBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      refreshAssistantMock.mockClear();
      nextCallId = 1;

      await act(async () => setPairedToken(`afs-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const values: Record<string, AutoFreshSegmentSettings> = {
        "mgr-a": mkSettings({ enabled: false }),
        "mgr-b": mkSettings({ enabled: true }),
      };
      const model: {
        savingEnabled: boolean | undefined;
        result: "saved" | "failed" | undefined;
        expectedOnSaved: number;
      } = {
        savingEnabled: undefined,
        result: undefined,
        expectedOnSaved: 0,
      };

      const onSaved = vi.fn((saved: AutoFreshSegmentSettings) => {
        values[curManager] = saved;
      });

      interface Tracked {
        call: ApiCall;
        scopeEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () =>
          root.render(<AutoFreshSegmentControl manager={curManager} value={values[curManager]} disabled={false} onSaved={onSaved} />),
        );
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(onSaved).toHaveBeenCalledTimes(model.expectedOnSaved);
        expect(refreshAssistantMock).toHaveBeenCalledTimes(model.expectedOnSaved);

        if (!mounted) return;
        const sw = getSwitch();
        expect(sw).not.toBeNull();
        expect(sw!.getAttribute("aria-checked")).toBe(String(model.savingEnabled ?? values[curManager].enabled));
        expect(sw!.disabled).toBe(model.savingEnabled !== undefined);
        expect(Boolean(getAlert())).toBe(model.result === "failed");
        if (model.savingEnabled !== undefined) {
          expect(getStatus()?.textContent).toBe("Saving…");
        } else if (model.result === "saved") {
          expect(getStatus()?.textContent).toBe("Saved");
        } else {
          expect(getStatus()).toBeNull();
        }
      };

      for (let step = 0; step < 48; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const livePut = pending.find((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const otherPuts = pending.filter((r) => r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (otherPuts.length > 0 && action < 55) {
            const req = rng.pick(otherPuts);
            const sameScope = req.call.manager === curManager && req.call.owner === curOwner;
            if (rng.bool(0.65)) {
              const saved = mkSettings({ ...values[req.call.manager], ...req.call.patch });
              if (sameScope) {
                model.expectedOnSaved++;
                hits.sameScopeUnmountedOnSaved++;
              } else {
                hits.crossScopeOnSavedBlocked++;
              }
              await act(async () => req.call.resolve({ manager: req.call.manager, auto_fresh_segment: saved }));
            } else {
              if (!sameScope) hits.crossScopeOnSavedBlocked++;
              await act(async () => req.call.reject(new Error(`unm-err-${req.call.id}`)));
            }
          } else if (action < 70) {
            const tok = rng.pick(tokens);
            await act(async () => setPairedToken(`${tok}-unm-s${seed}-${step}`));
            curOwner = credentialOwner();
            scopeEpoch++;
            hits.ownerSwitchSameManager++;
          } else {
            mounted = true;
            mountToken++;
            model.savingEnabled = undefined;
            model.result = undefined;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && livePut) {
          if (rng.bool(0.6)) {
            const saved = mkSettings({ ...values[livePut.call.manager], ...livePut.call.patch });
            model.savingEnabled = undefined;
            model.result = "saved";
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve({ manager: livePut.call.manager, auto_fresh_segment: saved }));
            await renderCurrent();
          } else {
            model.savingEnabled = undefined;
            model.result = "failed";
            hits.liveWriteFailed++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 48 && otherPuts.length > 0) {
          const req = rng.pick(otherPuts);
          const sameScope = req.mountToken !== mountToken
            ? req.call.manager === curManager && req.call.owner === curOwner
            : req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
          if (rng.bool(0.6)) {
            const saved = mkSettings({ ...values[req.call.manager], ...req.call.patch });
            if (sameScope) {
              model.expectedOnSaved++;
              hits.sameScopeUnmountedOnSaved++;
            } else {
              hits.crossScopeOnSavedBlocked++;
            }
            await act(async () => req.call.resolve({ manager: req.call.manager, auto_fresh_segment: saved }));
            if (sameScope) await renderCurrent();
          } else {
            if (!sameScope) hits.crossScopeOnSavedBlocked++;
            await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
          }
        } else if (action < 68 && model.savingEnabled === undefined) {
          const sw = getSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.savingEnabled = !values[curManager].enabled;
          model.result = undefined;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 75) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.savingEnabled = undefined;
          model.result = undefined;
          hits.ownerSwitchSameManager++;
        } else if (action < 84) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.savingEnabled = undefined;
          model.result = undefined;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.savingEnabled = undefined;
          model.result = undefined;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameManager).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.sameScopeUnmountedOnSaved).toBeGreaterThan(0);
    expect(hits.crossScopeOnSavedBlocked).toBeGreaterThan(0);
    expect(hits.liveWriteSucceeded).toBeGreaterThan(0);
    expect(hits.liveWriteFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
  });
});
