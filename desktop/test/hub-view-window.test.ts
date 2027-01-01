import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import type { BaseWindow, BrowserWindow, WebContentsView } from "electron";
import { DesktopRinger } from "../src/ring.js";
import { seeded } from "./seeded.js";

class MockWebContents extends EventEmitter {
  destroyed = false;
  closeCalls = 0;
  readonly emitDestroyedOnClose: boolean;

  constructor(emitDestroyedOnClose = false) {
    super();
    this.emitDestroyedOnClose = emitDestroyedOnClose;
  }

  isDestroyed(): boolean {
    return this.destroyed;
  }

  close(_opts?: { waitForBeforeUnload?: boolean }): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.closeCalls++;
    this.destroyed = true;
    if (this.emitDestroyedOnClose) this.emit("destroyed");
  }

  loadURL(_url: string): Promise<void> {
    if (this.destroyed) throw new Error("Object has been destroyed");
    return Promise.resolve();
  }

  destroyExternally(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.emit("destroyed");
  }
}

class MockHost extends EventEmitter {
  destroyed = false;
  vibrancyCalls: unknown[] = [];
  backgroundCalls: string[] = [];
  flashCalls: boolean[] = [];
  flashing = false;
  throwOnFlashTrue = false;
  throwOnFlashFalse = false;
  onFlashFrame?: (flag: boolean) => void;
  removedViews: unknown[] = [];

  readonly contentView = {
    removeChildView: (view: unknown) => {
      if (this.destroyed) throw new Error("Object has been destroyed");
      this.removedViews.push(view);
    },
  };

  isDestroyed(): boolean {
    return this.destroyed;
  }

  setVibrancy(type: unknown): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.vibrancyCalls.push(type);
  }

  setBackgroundColor(color: string): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    this.backgroundCalls.push(color);
  }

  flashFrame(flag: boolean): void {
    if (this.destroyed) throw new Error("Object has been destroyed");
    if (flag && this.throwOnFlashTrue) throw new Error("flashFrame(true) failed");
    if (!flag && this.throwOnFlashFalse) throw new Error("flashFrame(false) failed");
    this.flashCalls.push(flag);
    this.flashing = flag;
    this.onFlashFrame?.(flag);
  }

  closeExternally(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.emit("closed");
  }
}

class MockView {
  visible = true;
  backgroundCalls: string[] = [];

  constructor(readonly webContents: MockWebContents) {}

  getVisible(): boolean {
    if (this.webContents.destroyed) throw new Error("Object has been destroyed");
    return this.visible;
  }

  setBackgroundColor(color: string): void {
    if (this.webContents.destroyed) throw new Error("Object has been destroyed");
    this.backgroundCalls.push(color);
  }
}

let fixtureId = 0;
async function loadHubViewWindow(t: test.TestContext) {
  const id = ++fixtureId;
  const electronUrl = `virtual:electron-hub-view-window?case=${id}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      return specifier === "electron" ? { url: electronUrl, shortCircuit: true } : nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url !== electronUrl) return nextLoad(url, context);
      return { format: "module", shortCircuit: true, source: "export class BaseWindow {} export class WebContentsView {}" };
    },
  });
  t.after(() => hooks.deregister());
  const mod = await import(`../src/hub-view-window.js?case=${id}`) as typeof import("../src/hub-view-window.js");
  return mod.hubViewWindow;
}

test("external webContents destruction emits closed once, detaches view and host listener", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents();
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  let closedCount = 0;
  let destroyedDuringClosed = false;
  win.once("closed", () => {
    closedCount++;
    destroyedDuringClosed = win.isDestroyed();
  });

  webContents.destroyExternally();
  assert.equal(closedCount, 1);
  assert.equal(destroyedDuringClosed, true);
  assert.equal(win.isDestroyed(), true);
  assert.deepEqual(host.removedViews, [view]);
  assert.equal(host.listenerCount("closed"), 0);

  // Subsequent explicit destroy and host close are no-ops.
  win.destroy();
  host.closeExternally();
  assert.equal(closedCount, 1);
});

test("host window close closes provisional webContents and emits closed once", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents(true);
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  let closedCount = 0;
  let destroyedDuringClosed = false;
  win.once("closed", () => {
    closedCount++;
    destroyedDuringClosed = win.isDestroyed();
  });

  host.closeExternally();
  assert.equal(webContents.closeCalls, 1);
  assert.equal(webContents.isDestroyed(), true);
  assert.equal(closedCount, 1);
  assert.equal(destroyedDuringClosed, true);
  assert.equal(host.removedViews.length, 0);
  assert.equal(webContents.listenerCount("destroyed"), 0);
});

test("setVibrancy and setBackgroundColor are safe no-ops after teardown", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const webContents = new MockWebContents();
  const view = new MockView(webContents);
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

  win.setVibrancy("popover");
  win.setBackgroundColor("#112233");
  assert.deepEqual(host.vibrancyCalls, ["popover"]);
  assert.deepEqual(view.backgroundCalls, ["#112233"]);
  assert.deepEqual(host.backgroundCalls, ["#112233"]);

  win.destroy();
  assert.equal(host.listenerCount("closed"), 0);
  assert.doesNotThrow(() => win.setVibrancy("popover"));
  assert.doesNotThrow(() => win.setBackgroundColor("#445566"));
  assert.deepEqual(host.vibrancyCalls, ["popover"]);
  assert.deepEqual(view.backgroundCalls, ["#112233"]);
  assert.deepEqual(host.backgroundCalls, ["#112233"]);
});

test("seeded teardown interleavings always emit closed once and leave zero leaked listeners", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  for (let seed = 1; seed <= 120; seed++) {
    const next = seeded(seed);
    const host = new MockHost();
    const webContents = new MockWebContents(next(2) === 1);
    const view = new MockView(webContents);
    view.visible = next(2) === 1;
    const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);

    let closedCount = 0;
    let sawDestroyed = false;
    win.on("closed", () => {
      closedCount++;
      sawDestroyed = win.isDestroyed();
    });

    const ops = [
      () => win.destroy(),
      () => host.closeExternally(),
      () => webContents.destroyExternally(),
      () => win.setVibrancy(null),
      () => win.setBackgroundColor("#000000"),
    ];
    for (let step = 0; step < 6; step++) {
      ops[next(ops.length)]!();
    }
    win.destroy();
    host.closeExternally();
    webContents.destroyExternally();

    assert.equal(closedCount, 1, `seed ${seed}: closed must fire exactly once`);
    assert.equal(sawDestroyed, true, `seed ${seed}: isDestroyed must be true during closed`);
    assert.equal(win.isDestroyed(), true, `seed ${seed}: adapter must be destroyed`);
    assert.equal(webContents.isDestroyed(), true, `seed ${seed}: webContents must be closed`);
    assert.equal(host.listenerCount("closed"), 0, `seed ${seed}: host listener must not leak`);
    assert.equal(webContents.listenerCount("destroyed"), 0, `seed ${seed}: webContents listener must not leak`);
  }
});

const sampleRing = {
  id: "call_1",
  title: "Incoming call",
  body: "Ring body",
  answer: "Answer",
  decline: "Decline",
};

function createRingerForWindow(
  win: BrowserWindow,
  options: { throwShowInactive?: boolean } = {},
) {
  let closedNotifications = 0;
  const ringer = new DesktopRinger({
    notify: () => ({ close: () => { closedNotifications++; } }),
    attention: () => {
      if (!win.isDestroyed()) win.flashFrame(true);
      return () => { if (!win.isDestroyed()) win.flashFrame(false); };
    },
    showInactive: () => {
      if (options.throwShowInactive) throw new Error("showInactive failed");
    },
    focus: () => {},
    send: () => {},
  });
  return {
    ringer,
    get closedNotifications() { return closedNotifications; },
  };
}

test("shared host flashFrame stays active across two Hub views until both ringers stop in either order", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  for (const stopFirst of ["a", "b"] as const) {
    const host = new MockHost();
    const viewA = new MockView(new MockWebContents());
    const viewB = new MockView(new MockWebContents());
    const winA = hubViewWindow(host as unknown as BaseWindow, viewA as unknown as WebContentsView);
    const winB = hubViewWindow(host as unknown as BaseWindow, viewB as unknown as WebContentsView);
    const a = createRingerForWindow(winA);
    const b = createRingerForWindow(winB);

    a.ringer.ring({ ...sampleRing, id: "call_a" });
    assert.deepEqual(host.flashCalls, [true]);
    assert.equal(host.flashing, true);

    b.ringer.ring({ ...sampleRing, id: "call_b" });
    assert.deepEqual(host.flashCalls, [true, true]);
    assert.equal(host.flashing, true);
    assert.equal(a.ringer.size, 1);
    assert.equal(b.ringer.size, 1);

    if (stopFirst === "a") {
      a.ringer.stop("call_a");
      assert.equal(a.ringer.size, 0);
      assert.equal(b.ringer.size, 1);
      assert.deepEqual(host.flashCalls, [true, true], "stopping Hub A must not cancel Hub B taskbar flash");
      assert.equal(host.flashing, true);

      b.ringer.stop("call_b");
      assert.equal(b.ringer.size, 0);
      assert.deepEqual(host.flashCalls, [true, true, false]);
      assert.equal(host.flashing, false);
    } else {
      b.ringer.stop("call_b");
      assert.equal(b.ringer.size, 0);
      assert.equal(a.ringer.size, 1);
      assert.deepEqual(host.flashCalls, [true, true], "stopping Hub B must not cancel Hub A taskbar flash");
      assert.equal(host.flashing, true);

      a.ringer.stop("call_a");
      assert.equal(a.ringer.size, 0);
      assert.deepEqual(host.flashCalls, [true, true, false]);
      assert.equal(host.flashing, false);
    }
  }
});

test("new incoming call re-asserts host.flashFrame(true) after OS window focus clears prior flash", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const winA = hubViewWindow(host as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const winB = hubViewWindow(host as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const a = createRingerForWindow(winA);
  const b = createRingerForWindow(winB);

  a.ringer.ring({ ...sampleRing, id: "call_a" });
  assert.deepEqual(host.flashCalls, [true]);
  assert.equal(host.flashing, true);

  // Windows FlashWindowEx and Linux urgency hints clear native flashing when the host gains focus.
  host.flashing = false;

  // A subsequent incoming call on Hub B must re-trigger host.flashFrame(true) while Hub A's lease is still held.
  b.ringer.ring({ ...sampleRing, id: "call_b" });
  assert.deepEqual(host.flashCalls, [true, true]);
  assert.equal(host.flashing, true);

  // A second call on Hub A after another focus clear also re-triggers host.flashFrame(true).
  host.flashing = false;
  a.ringer.ring({ ...sampleRing, id: "call_a2" });
  assert.deepEqual(host.flashCalls, [true, true, true]);
  assert.equal(host.flashing, true);

  // Stopping Hub A's calls must keep host flashing while Hub B is still ringing.
  a.ringer.stopAll();
  assert.equal(a.ringer.size, 0);
  assert.equal(b.ringer.size, 1);
  assert.deepEqual(host.flashCalls, [true, true, true]);
  assert.equal(host.flashing, true);

  // Stopping the last call on Hub B turns host flashing off once.
  b.ringer.stop("call_b");
  assert.equal(b.ringer.size, 0);
  assert.deepEqual(host.flashCalls, [true, true, true, false]);
  assert.equal(host.flashing, false);
});

test("multiple concurrent calls on a single Hub view keep host flashing until the last call stops", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const view = new MockView(new MockWebContents());
  const win = hubViewWindow(host as unknown as BaseWindow, view as unknown as WebContentsView);
  const { ringer } = createRingerForWindow(win);

  ringer.ring({ ...sampleRing, id: "call_1" });
  ringer.ring({ ...sampleRing, id: "call_2" });
  assert.equal(ringer.size, 2);
  assert.deepEqual(host.flashCalls, [true, true]);
  assert.equal(host.flashing, true);

  // Re-ringing one call while another call is active must not flicker flash off.
  ringer.ring({ ...sampleRing, id: "call_2", body: "Updated ring" });
  assert.equal(ringer.size, 2);
  assert.deepEqual(host.flashCalls, [true, true, true]);
  assert.equal(host.flashing, true);

  ringer.stop("call_1");
  assert.equal(ringer.size, 1);
  assert.deepEqual(host.flashCalls, [true, true, true]);
  assert.equal(host.flashing, true);

  ringer.stop("call_2");
  assert.equal(ringer.size, 0);
  assert.deepEqual(host.flashCalls, [true, true, true, false]);
  assert.equal(host.flashing, false);
});

test("destroying a ringing Hub view releases its remaining flash leases without cancelling another view", async t => {
  const hubViewWindow = await loadHubViewWindow(t);

  // 1. Both destroy() and external webContents destruction release A's leases without turning off B's flash.
  for (const mode of ["destroy", "external"] as const) {
    const host = new MockHost();
    const wcA = new MockWebContents();
    const wcB = new MockWebContents();
    const winA = hubViewWindow(host as unknown as BaseWindow, new MockView(wcA) as unknown as WebContentsView);
    const winB = hubViewWindow(host as unknown as BaseWindow, new MockView(wcB) as unknown as WebContentsView);
    const a = createRingerForWindow(winA);
    const b = createRingerForWindow(winB);
    // Mirror main.ts closed -> removeIPC -> ringer.stopAll() cleanup ordering.
    winA.once("closed", () => a.ringer.stopAll());

    a.ringer.ring({ ...sampleRing, id: "call_a1" });
    a.ringer.ring({ ...sampleRing, id: "call_a2" });
    b.ringer.ring({ ...sampleRing, id: "call_b1" });
    assert.deepEqual(host.flashCalls, [true, true, true]);

    if (mode === "destroy") winA.destroy();
    else wcA.destroyExternally();

    assert.equal(a.ringer.size, 0);
    assert.equal(b.ringer.size, 1);
    assert.deepEqual(host.flashCalls, [true, true, true], `${mode}: destroying Hub A must keep Hub B flashing`);
    assert.equal(host.flashing, true);

    b.ringer.stop("call_b1");
    assert.equal(b.ringer.size, 0);
    assert.deepEqual(host.flashCalls, [true, true, true, false], `${mode}: Hub A leases must not leak after teardown`);
    assert.equal(host.flashing, false);
  }

  // 2. Destroying the only ringing view stops host flashing immediately.
  const hostSolo = new MockHost();
  const wcSolo = new MockWebContents();
  const winSolo = hubViewWindow(hostSolo as unknown as BaseWindow, new MockView(wcSolo) as unknown as WebContentsView);
  const solo = createRingerForWindow(winSolo);
  winSolo.once("closed", () => solo.ringer.stopAll());
  solo.ringer.ring({ ...sampleRing, id: "call_solo" });
  assert.deepEqual(hostSolo.flashCalls, [true]);
  wcSolo.destroyExternally();
  assert.deepEqual(hostSolo.flashCalls, [true, false]);
  assert.equal(hostSolo.flashing, false);

  // 3. A throwing host.flashFrame(false) during finalize() does not break teardown or leak leases.
  const hostThrow = new MockHost();
  const wcThrow = new MockWebContents();
  const viewThrow = new MockView(wcThrow);
  const winThrow = hubViewWindow(hostThrow as unknown as BaseWindow, viewThrow as unknown as WebContentsView);
  let closedCount = 0;
  winThrow.once("closed", () => { closedCount++; });
  winThrow.flashFrame(true);
  hostThrow.throwOnFlashFalse = true;
  assert.doesNotThrow(() => winThrow.destroy());
  assert.equal(closedCount, 1);
  assert.equal(winThrow.isDestroyed(), true);
  assert.equal(wcThrow.isDestroyed(), true);
  assert.deepEqual(hostThrow.removedViews, [viewThrow]);
  assert.equal(hostThrow.listenerCount("closed"), 0);

  // A subsequent view on the same host can acquire and release flash cleanly.
  hostThrow.throwOnFlashFalse = false;
  const winAfter = hubViewWindow(hostThrow as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  winAfter.flashFrame(true);
  winAfter.flashFrame(false);
  assert.deepEqual(hostThrow.flashCalls, [true, true, false]);
  assert.equal(hostThrow.flashing, false);
});

test("out-of-order webContents.destroyed window releases host flash lease once finalize runs", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  const host = new MockHost();
  const wc = new MockWebContents();
  const win = hubViewWindow(host as unknown as BaseWindow, new MockView(wc) as unknown as WebContentsView);
  const { ringer } = createRingerForWindow(win);
  let closedCount = 0;
  win.once("closed", () => { closedCount++; });

  ringer.ring({ ...sampleRing, id: "call_window" });
  assert.deepEqual(host.flashCalls, [true]);
  assert.equal(host.flashing, true);

  // Flip webContents.destroyed before the "destroyed" event fires; main.ts's isDestroyed() guard skips flashFrame(false).
  wc.destroyed = true;
  assert.equal(win.isDestroyed(), true);
  ringer.stop("call_window");
  assert.equal(ringer.size, 0);
  assert.deepEqual(host.flashCalls, [true]);
  assert.equal(host.flashing, true);
  assert.equal(closedCount, 0);

  // Once the "destroyed" event fires, finalize() releases the remaining lease and clears host flash once.
  wc.emit("destroyed");
  assert.equal(closedCount, 1);
  assert.deepEqual(host.flashCalls, [true, false]);
  assert.equal(host.flashing, false);
  assert.equal(host.listenerCount("closed"), 0);
  assert.equal(wc.listenerCount("destroyed"), 0);
});

test("duplicate stops, post-teardown calls, destroyed host, rollback, re-entrancy, and separate hosts stay isolated", async t => {
  const hubViewWindow = await loadHubViewWindow(t);

  // 1. Duplicate flashFrame(false) and non-ringing view flashFrame(false) never affect another view or underflow.
  const host = new MockHost();
  const winA = hubViewWindow(host as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const winB = hubViewWindow(host as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);

  winB.flashFrame(true);
  winA.flashFrame(false);
  winA.flashFrame(false);
  assert.deepEqual(host.flashCalls, [true]);

  winA.flashFrame(true);
  winA.flashFrame(false);
  winA.flashFrame(false);
  assert.deepEqual(host.flashCalls, [true, true], "extra false on A must not release B's lease");

  winB.flashFrame(false);
  winB.flashFrame(false);
  assert.deepEqual(host.flashCalls, [true, true, false]);
  assert.equal(host.flashing, false);

  // 2. Post-teardown calls on a destroyed view are no-ops.
  winA.destroy();
  assert.doesNotThrow(() => winA.flashFrame(true));
  assert.doesNotThrow(() => winA.flashFrame(false));
  assert.deepEqual(host.flashCalls, [true, true, false]);

  // 3. Separate BaseWindow hosts keep independent flash counts.
  const hostOther = new MockHost();
  const winOther = hubViewWindow(hostOther as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  winB.flashFrame(true);
  winOther.flashFrame(true);
  winOther.flashFrame(false);
  assert.equal(host.flashing, true);
  assert.equal(hostOther.flashing, false);
  assert.deepEqual(hostOther.flashCalls, [true, false]);

  // 4. Closing the host skips native flashFrame(false) and later calls are no-ops.
  host.closeExternally();
  assert.deepEqual(host.flashCalls, [true, true, false, true]);
  assert.doesNotThrow(() => winB.flashFrame(true));
  assert.doesNotThrow(() => winB.flashFrame(false));

  // 5. Already-destroyed host at construction ignores flashFrame.
  const deadWin = hubViewWindow(host as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  assert.doesNotThrow(() => deadWin.flashFrame(true));
  assert.doesNotThrow(() => deadWin.flashFrame(false));

  // 6. Error rollback when host.flashFrame(true) throws (idle and while another view holds a lease) or showInactive() throws,
  // and recovery when host.flashFrame(false) throws.
  const hostErr = new MockHost();
  const winErr = hubViewWindow(hostErr as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const winErrPeer = hubViewWindow(hostErr as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const ringerErr = createRingerForWindow(winErr);
  hostErr.throwOnFlashTrue = true;
  assert.doesNotThrow(() => ringerErr.ringer.ring({ ...sampleRing, id: "call_err" }));
  assert.equal(ringerErr.ringer.size, 0);
  assert.equal(ringerErr.closedNotifications, 1);
  assert.deepEqual(hostErr.flashCalls, []);

  // Throwing on flashFrame(true) while a peer view holds a lease rolls back only the failed view's lease.
  hostErr.throwOnFlashTrue = false;
  winErrPeer.flashFrame(true);
  assert.deepEqual(hostErr.flashCalls, [true]);
  hostErr.throwOnFlashTrue = true;
  assert.doesNotThrow(() => ringerErr.ringer.ring({ ...sampleRing, id: "call_err_active" }));
  assert.equal(ringerErr.ringer.size, 0);
  assert.equal(ringerErr.closedNotifications, 2);
  hostErr.throwOnFlashTrue = false;
  winErrPeer.flashFrame(false);
  assert.deepEqual(hostErr.flashCalls, [true, false]);
  assert.equal(hostErr.flashing, false);

  const ringerShowErr = createRingerForWindow(winErr, { throwShowInactive: true });
  assert.doesNotThrow(() => ringerShowErr.ringer.ring({ ...sampleRing, id: "call_show_err" }));
  assert.equal(ringerShowErr.ringer.size, 0);
  assert.equal(ringerShowErr.closedNotifications, 1);
  assert.deepEqual(hostErr.flashCalls, [true, false, true, false]);
  assert.equal(hostErr.flashing, false);

  winErr.flashFrame(true);
  hostErr.throwOnFlashFalse = true;
  assert.throws(() => winErr.flashFrame(false), /flashFrame\(false\) failed/);
  hostErr.throwOnFlashFalse = false;
  winErr.flashFrame(false);
  winErr.flashFrame(true);
  winErr.flashFrame(false);
  assert.deepEqual(hostErr.flashCalls, [true, false, true, false, true, true, false]);

  // 7. Re-entrant teardown and sibling lease acquire/release inside host.flashFrame(true) stay balanced.
  const hostReenter = new MockHost();
  const wcReenter = new MockWebContents();
  const winReenter = hubViewWindow(hostReenter as unknown as BaseWindow, new MockView(wcReenter) as unknown as WebContentsView);
  hostReenter.onFlashFrame = flag => {
    if (flag) wcReenter.destroyExternally();
  };
  winReenter.flashFrame(true);
  assert.deepEqual(hostReenter.flashCalls, [true, false]);
  assert.equal(hostReenter.flashing, false);

  // Re-entrant view destruction without "destroyed" event yet still rolls back the lease before returning.
  const hostFlagFlip = new MockHost();
  const wcFlagFlip = new MockWebContents();
  const winFlagFlip = hubViewWindow(hostFlagFlip as unknown as BaseWindow, new MockView(wcFlagFlip) as unknown as WebContentsView);
  hostFlagFlip.onFlashFrame = flag => {
    if (flag) wcFlagFlip.destroyed = true;
  };
  winFlagFlip.flashFrame(true);
  assert.deepEqual(hostFlagFlip.flashCalls, [true, false]);
  assert.equal(hostFlagFlip.flashing, false);
  wcFlagFlip.emit("destroyed");
  assert.deepEqual(hostFlagFlip.flashCalls, [true, false]);

  // Re-entrant sibling acquire+release during winA.flashFrame(true) must not turn off winA's lease.
  const hostSibling = new MockHost();
  const winSibA = hubViewWindow(hostSibling as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  const winSibB = hubViewWindow(hostSibling as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
  let reentered = false;
  hostSibling.onFlashFrame = flag => {
    if (flag && !reentered) {
      reentered = true;
      winSibB.flashFrame(true);
      winSibB.flashFrame(false);
    }
  };
  winSibA.flashFrame(true);
  assert.deepEqual(hostSibling.flashCalls, [true, true]);
  assert.equal(hostSibling.flashing, true);
  winSibA.flashFrame(false);
  assert.deepEqual(hostSibling.flashCalls, [true, true, false]);
  assert.equal(hostSibling.flashing, false);
});

test("seeded multi-view flashFrame and teardown interleavings match reference lease model", async t => {
  const hubViewWindow = await loadHubViewWindow(t);
  let multiViewOverlap = 0;
  let stopWhileOtherActive = 0;
  let destroyWhileOtherActive = 0;
  let destroyLastActive = 0;
  let duplicateFalseWhileOtherActive = 0;
  let throwOnTrueIdleInjected = 0;
  let throwOnTrueActiveInjected = 0;
  let throwOnFalseInjected = 0;
  let reflashAfterFocusClear = 0;
  let hostCloseWhileFlashing = 0;
  let host2ActiveDuringHost1Transitions = 0;

  for (let seed = 1; seed <= 120; seed++) {
    const next = seeded(seed);
    const host1 = new MockHost();
    const host2 = new MockHost();
    const views = [0, 1, 2].map(() => {
      const wc = new MockWebContents(next(2) === 1);
      const view = new MockView(wc);
      const win = hubViewWindow(host1 as unknown as BaseWindow, view as unknown as WebContentsView);
      let closedCount = 0;
      win.on("closed", () => { closedCount++; });
      return { wc, view, win, get closedCount() { return closedCount; } };
    });
    const wcOther = new MockWebContents();
    const winOther = hubViewWindow(host2 as unknown as BaseWindow, new MockView(wcOther) as unknown as WebContentsView);

    // Independent reference state machine for shared host1 and isolated host2.
    const leases = [0, 0, 0];
    const alive = [true, true, true];
    let host1Alive = true;
    const expectedCalls: boolean[] = [];
    let expectedFlashing = false;
    let host2Leases = 0;
    const totalLeases = () => leases[0]! + leases[1]! + leases[2]!;

    for (let step = 0; step < 30; step++) {
      const prevCalls = expectedCalls.length;
      const action = next(21);
      if (action < 7) {
        // flashFrame(true) on a view of host1 (with occasional native throw on both idle and active hosts).
        const idx = next(3);
        const fail = next(8) === 0;
        host1.throwOnFlashTrue = fail;
        const willCallHost = alive[idx]! && host1Alive;
        if (willCallHost && fail) {
          if (totalLeases() === 0) throwOnTrueIdleInjected++;
          else throwOnTrueActiveInjected++;
          assert.throws(() => views[idx]!.win.flashFrame(true), /flashFrame\(true\) failed/);
        } else {
          views[idx]!.win.flashFrame(true);
          if (alive[idx]! && host1Alive) {
            if (totalLeases() > 0 && !expectedFlashing) reflashAfterFocusClear++;
            expectedCalls.push(true);
            expectedFlashing = true;
            leases[idx]! += 1;
            const activeViews = leases.filter(n => n > 0).length;
            if (activeViews >= 2) multiViewOverlap++;
          }
        }
        host1.throwOnFlashTrue = false;
      } else if (action < 14) {
        // flashFrame(false) on a view of host1 (with occasional native throw).
        const idx = next(3);
        const fail = next(8) === 0;
        const hadLease = leases[idx]! > 0;
        if (!hadLease && totalLeases() > 0) duplicateFalseWhileOtherActive++;
        const releasingLast = hadLease && totalLeases() === 1 && host1Alive;
        host1.throwOnFlashFalse = fail;
        if (releasingLast && fail) {
          throwOnFalseInjected++;
          assert.throws(() => views[idx]!.win.flashFrame(false), /flashFrame\(false\) failed/);
          leases[idx]! -= 1;
          // MockHost did not flip flashing because it threw, while adapter cleared its lease count.
        } else {
          views[idx]!.win.flashFrame(false);
          if (hadLease) {
            leases[idx]! -= 1;
            if (totalLeases() > 0 && leases[idx]! === 0) stopWhileOtherActive++;
            if (totalLeases() === 0 && host1Alive) {
              expectedCalls.push(false);
              expectedFlashing = false;
            }
          }
        }
        host1.throwOnFlashFalse = false;
      } else if (action < 17) {
        // Teardown a single view via destroy() or external webContents destruction.
        const idx = next(3);
        const useExternal = next(2) === 1;
        const hadLeases = leases[idx]! > 0;
        const othersActive = totalLeases() - leases[idx]! > 0;
        if (alive[idx]!) {
          alive[idx] = false;
          if (hadLeases && host1Alive) {
            if (othersActive) destroyWhileOtherActive++;
            else {
              destroyLastActive++;
              expectedCalls.push(false);
              expectedFlashing = false;
            }
          }
          leases[idx] = 0;
        }
        if (useExternal) views[idx]!.wc.destroyExternally();
        else views[idx]!.win.destroy();
      } else if (action === 17) {
        // Close host1 (low frequency so multi-view overlap runs thoroughly first).
        if (host1Alive && next(3) === 0) {
          if (totalLeases() > 0) hostCloseWhileFlashing++;
          host1Alive = false;
          for (let i = 0; i < 3; i++) {
            alive[i] = false;
            leases[i] = 0;
          }
          host1.closeExternally();
        }
      } else if (action === 18) {
        // Simulate OS window focus clearing the native flash while leases remain active.
        if (host1Alive && expectedFlashing) {
          host1.flashing = false;
          expectedFlashing = false;
        }
      } else {
        // Exercise isolated host2 concurrently.
        if (next(2) === 0) {
          winOther.flashFrame(true);
          host2Leases++;
        } else {
          winOther.flashFrame(false);
          if (host2Leases > 0) host2Leases--;
        }
      }

      if (expectedCalls.length > prevCalls && host2Leases > 0) host2ActiveDuringHost1Transitions++;

      assert.deepEqual(host1.flashCalls, expectedCalls, `seed ${seed} step ${step}: host1 flash call history mismatch`);
      assert.equal(host1.flashing, expectedFlashing, `seed ${seed} step ${step}: host1 flashing state mismatch`);
      assert.equal(host2.flashing, host2Leases > 0, `seed ${seed} step ${step}: host2 isolation violated`);
    }

    // Final cleanup: destroy remaining views on host1 and verify zero leaked leases or listeners.
    for (let i = 0; i < 3; i++) {
      if (alive[i]!) {
        const wasLast = leases[i]! > 0 && totalLeases() === leases[i]!;
        alive[i] = false;
        leases[i] = 0;
        if (wasLast && host1Alive) {
          expectedCalls.push(false);
          expectedFlashing = false;
        }
      }
      views[i]!.win.destroy();
      assert.equal(views[i]!.closedCount, 1, `seed ${seed} view ${i}: closed must emit once`);
      assert.equal(views[i]!.wc.listenerCount("destroyed"), 0, `seed ${seed} view ${i}: webContents listener leaked`);
    }
    assert.equal(host1.listenerCount("closed"), 0, `seed ${seed}: host1 closed listener leaked`);
    assert.deepEqual(host1.flashCalls, expectedCalls, `seed ${seed}: final host1 flashCalls mismatch`);
    assert.equal(host1.flashing, expectedFlashing, `seed ${seed}: final host1 flashing state mismatch`);
    if (host1Alive) {
      // Probe with a fresh view to confirm host1's internal lease count is strictly 0 (not leaked).
      const probeWin = hubViewWindow(host1 as unknown as BaseWindow, new MockView(new MockWebContents()) as unknown as WebContentsView);
      const beforeProbe = host1.flashCalls.length;
      probeWin.flashFrame(true);
      probeWin.flashFrame(false);
      assert.deepEqual(host1.flashCalls.slice(beforeProbe), [true, false], `seed ${seed}: host1 lease count leaked`);
      assert.equal(host1.flashing, false, `seed ${seed}: live host1 must clear flashing cleanly`);
      probeWin.destroy();
    }
    winOther.destroy();
    assert.equal(host2.flashing, false, `seed ${seed}: host2 must stop flashing after teardown`);
  }

  // Anti-vacuity gates: verify every critical interleaving path ran across the seeded corpus.
  assert.ok(multiViewOverlap > 0, "seeded model must exercise multi-view concurrent flashing");
  assert.ok(stopWhileOtherActive > 0, "seeded model must exercise stopping one view while another still flashes");
  assert.ok(destroyWhileOtherActive > 0, "seeded model must exercise destroying a ringing view while another still flashes");
  assert.ok(destroyLastActive > 0, "seeded model must exercise destroying the last ringing view on a live host");
  assert.ok(duplicateFalseWhileOtherActive > 0, "seeded model must exercise duplicate false while another view flashes");
  assert.ok(throwOnTrueIdleInjected > 0, "seeded model must exercise flashFrame(true) throw rollback on idle host");
  assert.ok(throwOnTrueActiveInjected > 0, "seeded model must exercise flashFrame(true) throw rollback while active");
  assert.ok(throwOnFalseInjected > 0, "seeded model must exercise flashFrame(false) throw recovery");
  assert.ok(reflashAfterFocusClear > 0, "seeded model must exercise re-flashing after OS focus clears flash");
  assert.ok(hostCloseWhileFlashing > 0, "seeded model must exercise host close while flashing");
  assert.ok(host2ActiveDuringHost1Transitions > 0, "seeded model must exercise concurrent isolated hosts");
});
