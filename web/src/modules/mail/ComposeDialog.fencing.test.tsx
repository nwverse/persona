// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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

const transport = vi.hoisted(() => vi.fn<(path: string, init?: unknown) => Promise<unknown>>());
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: unknown) => transport(path, init),
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast,
}));

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { ItemManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { ComposeDialog } from "./ComposeDialog";
import { newDraft, type ComposeDraft } from "./mail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred {
  promise: Promise<void>;
  resolve: () => void;
  reject: (err: Error) => void;
}

function deferred(): Deferred {
  let resolve!: () => void;
  let reject!: (err: Error) => void;
  const promise = new Promise<void>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const accounts = [{ id: "acc-1", name: "Primary", email: "sender@example.com" }];

const makeInitial = (body = ""): ComposeDraft => ({
  ...newDraft("acc-1"),
  to: "recipient@example.com",
  subject: "Initial subject",
  body,
});

async function flush(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;
let seq = 0;

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const bodyField = () => dialog()!.querySelector<HTMLTextAreaElement>("textarea")!;
const button = (label: string) => [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === label)!;
const sendButton = () => button(t("inbox-composedialog.send"));
const cancelButton = () => button(t("common.cancel"));

function typeBody(value: string): void {
  act(() => {
    const el = bodyField();
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  setRosterDefault("mgr-default");
  setToken(`compose-owner-a-${++seq}`);
  transport.mockReset();
  toast.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
});

describe("ComposeDialog credential owner fencing", () => {
  it("purges retained drafts and resets live form state when the credential owner changes", async () => {
    const draftKey = `cred-leak-${++seq}`;
    const onClose = vi.fn();
    const render = (initial = makeInitial()) =>
      act(() => {
        root.render(
          <ItemManager.Provider value="mgr-default">
            <ComposeDialog draftKey={draftKey} initial={initial} accounts={accounts} onClose={onClose} />
          </ItemManager.Provider>,
        );
      });

    render();
    typeBody("Owner A confidential draft");
    // Dismiss via Escape so Owner A's draft is retained in memory.
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    act(() => root.render(null));

    // Switch credential owner; Owner B opening the same draftKey must never see Owner A's draft.
    await act(async () => {
      setToken(`compose-owner-b-${++seq}`);
    });
    render();
    expect(bodyField().value).toBe("");

    // Edit while open under Owner B, then switch to Owner C without unmounting the parent.
    typeBody("Owner B unsent draft");
    await act(async () => {
      setToken(`compose-owner-c-${++seq}`);
    });
    await flush();
    expect(bodyField().value).toBe("");
  });

  it("suppresses toast, onClose, error display, and failed draft restore from an in-flight send after credential switch", async () => {
    const draftKey = `cred-inflight-${++seq}`;
    const onClose = vi.fn();
    const sendA = deferred();
    const sendFailA = deferred();
    transport.mockReturnValueOnce(sendA.promise).mockReturnValueOnce(sendFailA.promise);

    const render = () =>
      act(() => {
        root.render(
          <ItemManager.Provider value="mgr-default">
            <ComposeDialog draftKey={draftKey} initial={makeInitial()} accounts={accounts} onClose={onClose} />
          </ItemManager.Provider>,
        );
      });

    // Scenario 1: Owner A sends, switches to Owner B while in flight, Owner A's send succeeds.
    render();
    typeBody("Owner A message 1");
    act(() => sendButton().click());
    expect(transport).toHaveBeenCalledTimes(1);

    await act(async () => {
      setToken(`compose-owner-b-${++seq}`);
    });
    await flush();
    typeBody("Owner B draft in progress");

    await act(async () => sendA.resolve());
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(bodyField().value).toBe("Owner B draft in progress");

    // Scenario 2: Owner B sends, switches to Owner C while in flight, Owner B's send fails.
    act(() => sendButton().click());
    expect(transport).toHaveBeenCalledTimes(2);
    await act(async () => {
      setToken(`compose-owner-c-${++seq}`);
    });
    await flush();
    expect(bodyField().value).toBe("");

    await act(async () => sendFailA.reject(new Error("Owner B transport failure")));
    await flush();
    expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    // Unmount and reopen under Owner C: Owner B's failed draft must NOT have been restored into Owner C.
    act(() => root.render(null));
    render();
    expect(bodyField().value).toBe("");
  });

  it("isolates drafts, live edits, and in-flight send settlements across bounded seeded owner/manager interleavings", async () => {
    interface PendingSend {
      id: number;
      ownerSeq: number;
      manager: "m1" | "m2";
      body: string;
      d: Deferred;
    }

    type Action =
      | { kind: "open"; manager: "m1" | "m2" }
      | { kind: "edit"; body: string }
      | { kind: "dismiss" }
      | { kind: "cancel" }
      | { kind: "send" }
      | { kind: "switchOwner" }
      | { kind: "settle"; sendId: number; ok: boolean };

    interface ModelState {
      ownerSeq: number;
      open: boolean;
      manager: "m1" | "m2";
      liveBody: string;
      sendingId: number | null;
      errorVisible: boolean;
      keptByManager: Record<"m1" | "m2", string | null>;
      pendingRestoreByManager: Record<"m1" | "m2", number | null>;
      pendingSends: PendingSend[];
      sentToasts: number;
      closeCalls: number;
    }

    const cov = {
      ownerSwitchesWithKeptDraft: 0,
      ownerSwitchesWithOpenDirtyDraft: 0,
      ownerSwitchesDuringInFlightSend: 0,
      staleSendOkDropped: 0,
      staleSendFailDropped: 0,
      sameOwnerFailRestoredOffscreen: 0,
      sameOwnerSendSucceeded: 0,
      managerIsolationChecked: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const draftKey = `mbt-compose-${++seq}`;
      let nextSendId = 1;
      let ownerCounter = 1;
      let currentManager: "m1" | "m2" = "m1";
      let currentOpen = false;
      let closeCalls = 0;
      const pendingById = new Map<number, PendingSend>();

      transport.mockReset();
      toast.mockClear();

      transport.mockImplementation((path, init) => {
        if (path !== "/mail/send") throw new Error(`unexpected path: ${path}`);
        const payload = (init as { json?: { text?: string } } | undefined)?.json;
        const d = deferred();
        const entry: PendingSend = {
          id: nextSendId++,
          ownerSeq: ownerCounter,
          manager: currentManager,
          body: payload?.text ?? "",
          d,
        };
        pendingById.set(entry.id, entry);
        return d.promise;
      });

      const renderDialog = (open: boolean, manager: "m1" | "m2") => {
        currentOpen = open;
        currentManager = manager;
        act(() => {
          root.render(
            open ? (
              <ItemManager.Provider value={manager}>
                <ComposeDialog
                  draftKey={draftKey}
                  initial={makeInitial("")}
                  accounts={accounts}
                  onClose={() => {
                    closeCalls += 1;
                    currentOpen = false;
                    root.render(null);
                  }}
                />
              </ItemManager.Provider>
            ) : null,
          );
        });
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { open: boolean; body: string | null; hasError: boolean; toasts: number; closes: number }
      > = {
        name: "compose-dialog-credential-fencing",
        async initial() {
          pendingById.clear();
          nextSendId = 1;
          ownerCounter = 1;
          closeCalls = 0;
          toast.mockClear();
          await act(async () => root.unmount());
          root = createRoot(host);
          await act(async () => {
            setToken(`mbt-owner-${seed}-${ownerCounter}`);
          });
          renderDialog(true, "m1");
          return {
            ownerSeq: ownerCounter,
            open: true,
            manager: "m1",
            liveBody: "",
            sendingId: null,
            errorVisible: false,
            keptByManager: { m1: null, m2: null },
            pendingRestoreByManager: { m1: null, m2: null },
            pendingSends: [],
            sentToasts: 0,
            closeCalls: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.open) {
            list.push({ kind: "open", manager: rng.pick(["m1", "m2"] as const) });
          } else {
            if (s.sendingId === null) {
              list.push({ kind: "edit", body: rng.pick(["alpha", "beta", "gamma", ""]) });
              list.push({ kind: "send" });
            }
            list.push({ kind: "dismiss" });
            list.push({ kind: "cancel" });
            const otherMgr = s.manager === "m1" ? "m2" : "m1";
            list.push({ kind: "open", manager: otherMgr });
          }
          list.push({ kind: "switchOwner" });
          if (s.pendingSends.length > 0) {
            const p = rng.pick(s.pendingSends);
            list.push({ kind: "settle", sendId: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            keptByManager: { ...s.keptByManager },
            pendingRestoreByManager: { ...s.pendingRestoreByManager },
            pendingSends: [...s.pendingSends],
          };

          switch (action.kind) {
            case "open": {
              if (s.open && s.manager !== action.manager) {
                cov.managerIsolationChecked += 1;
                if (s.sendingId === null) {
                  next.keptByManager[s.manager] = s.liveBody !== "" ? s.liveBody : null;
                }
              }
              renderDialog(true, action.manager);
              next.open = true;
              next.manager = action.manager;
              next.liveBody = next.keptByManager[action.manager] ?? "";
              next.pendingRestoreByManager[action.manager] = null;
              next.sendingId = null;
              next.errorVisible = false;
              break;
            }
            case "edit": {
              typeBody(action.body);
              next.liveBody = action.body;
              next.errorVisible = false;
              break;
            }
            case "dismiss": {
              act(() => {
                document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
              });
              if (s.sendingId === null) {
                next.keptByManager[s.manager] = s.liveBody !== "" ? s.liveBody : null;
              }
              next.open = false;
              next.liveBody = "";
              next.sendingId = null;
              next.errorVisible = false;
              next.closeCalls += 1;
              break;
            }
            case "cancel": {
              act(() => cancelButton().click());
              next.keptByManager[s.manager] = null;
              next.pendingRestoreByManager[s.manager] = null;
              next.open = false;
              next.liveBody = "";
              next.sendingId = null;
              next.errorVisible = false;
              next.closeCalls += 1;
              break;
            }
            case "send": {
              const before = new Set(pendingById.keys());
              act(() => sendButton().click());
              let created: PendingSend | undefined;
              for (const [id, entry] of pendingById) {
                if (!before.has(id)) created = entry;
              }
              expect(created).toBeDefined();
              next.pendingSends.push(created!);
              next.sendingId = created!.id;
              next.keptByManager[s.manager] = null;
              next.pendingRestoreByManager[s.manager] = created!.id;
              break;
            }
            case "switchOwner": {
              if (s.keptByManager.m1 !== null || s.keptByManager.m2 !== null) cov.ownerSwitchesWithKeptDraft += 1;
              if (s.open && s.liveBody !== "") cov.ownerSwitchesWithOpenDirtyDraft += 1;
              if (s.pendingSends.some((p) => p.ownerSeq === s.ownerSeq)) cov.ownerSwitchesDuringInFlightSend += 1;
              ownerCounter += 1;
              await act(async () => {
                setToken(`mbt-owner-${seed}-${ownerCounter}`);
              });
              await flush();
              next.ownerSeq = ownerCounter;
              next.keptByManager = { m1: null, m2: null };
              next.pendingRestoreByManager = { m1: null, m2: null };
              next.sendingId = null;
              next.errorVisible = false;
              if (next.open) next.liveBody = "";
              break;
            }
            case "settle": {
              const target = next.pendingSends.find((p) => p.id === action.sendId)!;
              next.pendingSends = next.pendingSends.filter((p) => p.id !== action.sendId);
              pendingById.delete(action.sendId);
              await act(async () => {
                if (action.ok) target.d.resolve();
                else target.d.reject(new Error("Synthetic send error"));
              });
              await flush();

              const sameOwner = target.ownerSeq === next.ownerSeq;
              if (!sameOwner) {
                if (action.ok) cov.staleSendOkDropped += 1;
                else cov.staleSendFailDropped += 1;
              } else if (action.ok) {
                cov.sameOwnerSendSucceeded += 1;
                next.sentToasts += 1;
                if (next.pendingRestoreByManager[target.manager] === target.id) {
                  next.pendingRestoreByManager[target.manager] = null;
                }
                if (next.open && next.sendingId === target.id) {
                  next.open = false;
                  next.liveBody = "";
                  next.sendingId = null;
                  next.errorVisible = false;
                  next.closeCalls += 1;
                }
              } else {
                if (next.open && next.sendingId === target.id) {
                  next.sendingId = null;
                  next.errorVisible = true;
                } else if (next.pendingRestoreByManager[target.manager] === target.id) {
                  cov.sameOwnerFailRestoredOffscreen += 1;
                  next.keptByManager[target.manager] = target.body;
                }
                if (next.pendingRestoreByManager[target.manager] === target.id) {
                  next.pendingRestoreByManager[target.manager] = null;
                }
              }
              break;
            }
          }

          const dlg = dialog();
          return {
            state: next,
            observed: {
              open: currentOpen && dlg !== null,
              body: dlg ? bodyField().value : null,
              hasError: dlg ? dlg.querySelector('[role="alert"]') !== null : false,
              toasts: toast.mock.calls.length,
              closes: closeCalls,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.open !== stateAfter.open) errs.push(`open=${String(observed.open)} expected=${String(stateAfter.open)}`);
          const expectedBody = stateAfter.open ? stateAfter.liveBody : null;
          if (observed.body !== expectedBody) errs.push(`body=${JSON.stringify(observed.body)} expected=${JSON.stringify(expectedBody)}`);
          if (observed.hasError !== stateAfter.errorVisible) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.errorVisible)}`);
          }
          if (observed.toasts !== stateAfter.sentToasts) {
            errs.push(`toasts=${observed.toasts} expected=${stateAfter.sentToasts}`);
          }
          if (observed.closes !== stateAfter.closeCalls) {
            errs.push(`closes=${observed.closes} expected=${stateAfter.closeCalls}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.ownerSwitchesWithKeptDraft).toBeGreaterThan(0);
    expect(cov.ownerSwitchesWithOpenDirtyDraft).toBeGreaterThan(0);
    expect(cov.ownerSwitchesDuringInFlightSend).toBeGreaterThan(0);
    expect(cov.staleSendOkDropped).toBeGreaterThan(0);
    expect(cov.staleSendFailDropped).toBeGreaterThan(0);
    expect(cov.sameOwnerFailRestoredOffscreen).toBeGreaterThan(0);
    expect(cov.sameOwnerSendSucceeded).toBeGreaterThan(0);
    expect(cov.managerIsolationChecked).toBeGreaterThan(0);
  });
});
