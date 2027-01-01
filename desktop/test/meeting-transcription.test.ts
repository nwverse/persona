import assert from "node:assert/strict";
import { spawnSync, type ChildProcessWithoutNullStreams } from "node:child_process";
import { EventEmitter } from "node:events";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PassThrough, Writable } from "node:stream";
import { test } from "node:test";
import { DesktopMeetingTranscription, meetingTranscriptionHelperPath } from "../src/meeting-transcription.js";

class FakeChild extends EventEmitter {
  stdin = new PassThrough();
  stdout = new PassThrough();
  stderr = new PassThrough();
  killed = false;
  killedSignal: NodeJS.Signals | number | undefined;
  signals: (NodeJS.Signals | number | undefined)[] = [];
  kill(signal?: NodeJS.Signals | number) {
    this.killed = true;
    this.killedSignal = signal;
    this.signals.push(signal);
    return true;
  }
  emitEvent(event: object) {
    this.stdout.write(JSON.stringify(event) + "\n");
  }
}

test("meeting helper streams ready, level, interim, line, pause/resume, stop and ended", () => {
  const child = new FakeChild();
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => child as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(controller.start("zh-CN"), true);
  assert.equal(controller.start("zh-CN"), false);
  assert.equal(child.stdin.read()?.toString(), "begin zh-CN\n");

  child.emitEvent({ type: "ready" });
  child.emitEvent({ type: "level", rms: 0.45 });
  child.emitEvent({ type: "interim", start: 0.5, end: 1.8, text: "大家好" });
  child.emitEvent({ type: "line", start: 0.5, end: 2.4, text: "大家好，开始开会。" });

  controller.pause(true);
  assert.equal(child.stdin.read()?.toString(), "pause\n");
  controller.pause(false);
  assert.equal(child.stdin.read()?.toString(), "resume\n");

  controller.stop();
  assert.equal(child.stdin.read()?.toString(), "stop\n");
  child.emitEvent({ type: "line", start: 2.5, end: 4.1, text: "第一项议题。" });
  child.emitEvent({ type: "ended" });

  assert.deepEqual(events, [
    { type: "ready" },
    { type: "level", rms: 0.45 },
    { type: "interim", start: 0.5, end: 1.8, text: "大家好" },
    { type: "line", start: 0.5, end: 2.4, text: "大家好，开始开会。" },
    { type: "line", start: 2.5, end: 4.1, text: "第一项议题。" },
    { type: "ended" },
  ]);
  assert.equal(child.killed, true);
});

test("defaults locale to zh-CN and sanitizes newlines in begin command", () => {
  const child = new FakeChild();
  const controller = new DesktopMeetingTranscription(
    () => {},
    "helper",
    () => child as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(controller.start(), true);
  assert.equal(child.stdin.read()?.toString(), "begin zh-CN\n");
  controller.cancel();

  const child2 = new FakeChild();
  const c2 = new DesktopMeetingTranscription(
    () => {},
    "helper",
    () => child2 as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(c2.start("en-US\ncancel"), true);
  assert.equal(child2.stdin.read()?.toString(), "begin en-US cancel\n");
  c2.cancel();
});

test("cancel sends cancel, kills child, and silences later events; unsupported returns false", () => {
  const child = new FakeChild();
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => child as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  controller.start("zh-CN");
  child.stdin.read();
  controller.cancel();
  assert.equal(child.stdin.read()?.toString(), "cancel\n");
  assert.equal(child.killed, true);
  assert.equal(child.killedSignal, "SIGKILL");
  child.emitEvent({ type: "line", start: 0, end: 1, text: "late" });
  child.emitEvent({ type: "ended" });
  assert.deepEqual(events, []);

  const missing = new DesktopMeetingTranscription(() => {}, "missing", undefined, () => false);
  assert.equal(missing.supported(), false);
  assert.equal(missing.start("zh-CN"), false);
});

test("packaged meeting helper resolves outside app.asar", () => {
  assert.equal(
    meetingTranscriptionHelperPath("/app/app.asar"),
    join("/app", "app.asar.unpacked", "dist", "native", "macos-meeting-transcribe"),
  );
});

test("forwards all supported error codes including model-unavailable and ignores malformed lines", () => {
  const child = new FakeChild();
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => child as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  controller.start("zh-CN");
  child.stdout.write("not json\n");
  child.emitEvent({ type: "line", start: -1, end: 2, text: "bad start" });
  child.emitEvent({ type: "line", start: 5, end: 2, text: "bad end" });
  child.emitEvent({ type: "error", code: "unknown-code" });
  child.emitEvent({ type: "error", code: "model-unavailable", message: "zh-CN asset missing" });
  child.emit("exit", 0, null);
  assert.deepEqual(events, [{ type: "error", code: "model-unavailable", message: "zh-CN asset missing" }]);
});

test("exit drains buffered stdout final line and ended before synthesizing terminal event", async () => {
  const child = new FakeChild();
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => child as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  controller.start("zh-CN");
  child.emit("exit", 0, null);
  child.emitEvent({ type: "line", start: 1, end: 3, text: "最后一句。" });
  child.emitEvent({ type: "ended" });
  child.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(events, [
    { type: "line", start: 1, end: 3, text: "最后一句。" },
    { type: "ended" },
  ]);

  const crashChild = new FakeChild();
  const crashEvents: object[] = [];
  const crashController = new DesktopMeetingTranscription(
    e => crashEvents.push(e),
    "helper",
    () => crashChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  crashController.start("zh-CN");
  crashChild.emit("exit", 1, null);
  crashChild.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(crashEvents, [{ type: "error", code: "failed" }]);
});

test("stop absorbs broken stdin and enforces timeout fallback", async () => {
  const brokenChild = new FakeChild();
  brokenChild.stdin = new Writable({
    write(_chunk, _encoding, callback) {
      callback(Object.assign(new Error("write EPIPE"), { code: "EPIPE" }));
    },
  }) as unknown as PassThrough;
  const controller = new DesktopMeetingTranscription(
    () => {},
    "helper",
    () => brokenChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  controller.start("zh-CN");
  assert.doesNotThrow(() => controller.stop());
  controller.cancel();

  const slowChild = new FakeChild();
  const events: object[] = [];
  const slowController = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => slowChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  slowController.start("zh-CN");
  slowController.stop();
  await new Promise(resolve => setTimeout(resolve, 3100));
  assert.deepEqual(events.at(-1), { type: "ended" });
  assert.equal(slowChild.killed, true);
  assert.equal(slowChild.killedSignal, "SIGKILL");
});

test("terminal events clear active child before invoking send so restarts and throwing listeners do not wedge", () => {
  const children: FakeChild[] = [];
  let restarted = false;
  const controller = new DesktopMeetingTranscription(
    event => {
      if (event.type === "ended" && children.length === 1) {
        restarted = controller.start("zh-CN");
      }
    },
    "helper",
    () => {
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(controller.start("zh-CN"), true);
  children[0]!.emitEvent({ type: "ended" });
  assert.equal(restarted, true);
  assert.equal(children.length, 2);
  controller.cancel();
});

test("terminal ended/error events escalate hung helpers to SIGKILL, clean exits skip SIGKILL, and control chars are stripped", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const children: FakeChild[] = [];
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => {
      const c = new FakeChild();
      children.push(c);
      return c as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );

  // 1. Control characters including NUL and ESC must be stripped from begin <lang>.
  assert.equal(controller.start("en-US\u0000\u001b\u007f"), true);
  assert.equal(children[0]!.stdin.read()?.toString(), "begin en-US\n");

  // 2. Helper emitting "ended" then hanging on SIGTERM must escalate to SIGKILL.
  const hungEnded = children[0]!;
  hungEnded.emitEvent({ type: "ended" });
  assert.deepEqual(hungEnded.signals, [undefined]);
  t.mock.timers.tick(2000);
  assert.deepEqual(hungEnded.signals, [undefined, "SIGKILL"]);

  // 3. Helper emitting "error" and exiting cleanly on SIGTERM must NOT receive SIGKILL.
  assert.equal(controller.start("zh-CN"), true);
  const cleanErr = children[1]!;
  cleanErr.emitEvent({ type: "error", code: "audio-capture" });
  assert.deepEqual(cleanErr.signals, [undefined]);
  cleanErr.emit("exit", 0, "SIGTERM");
  t.mock.timers.tick(2000);
  assert.deepEqual(cleanErr.signals, [undefined]);

  // 4. Spawned helper emitting "error" event must be terminated rather than leaked.
  assert.equal(controller.start("zh-CN"), true);
  const errored = children[2]!;
  errored.emit("error", new Error("pipe broken"));
  assert.equal(errored.killed, true);
  assert.deepEqual(errored.signals, ["SIGKILL"]);
});

test("seeded interleavings: every retired meeting helper exits cleanly or receives SIGKILL with single terminal event", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (let seed = 1; seed <= 40; seed++) {
    let state = (seed * 2654435761) >>> 0;
    const rand = () => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state;
    };
    const tracked: { child: FakeChild; exited: boolean }[] = [];
    let activeTerminals = 0;
    let active = false;
    const controller = new DesktopMeetingTranscription(
      event => {
        if (event.type === "ended" || event.type === "error") {
          activeTerminals += 1;
          assert.equal(activeTerminals, 1, `seed=${seed}: duplicate terminal event`);
          assert.equal(active, true, `seed=${seed}: terminal event while idle`);
          active = false;
        }
      },
      "helper",
      () => {
        const child = new FakeChild();
        tracked.push({ child, exited: false });
        return child as unknown as ChildProcessWithoutNullStreams;
      },
      () => true,
    );

    for (let step = 0; step < 12; step++) {
      const op = rand() % 8;
      const latest = tracked.at(-1);
      if (op === 0) {
        if (controller.start("zh-CN")) {
          active = true;
          activeTerminals = 0;
        }
      } else if (op === 1 && latest) {
        latest.child.emitEvent({ type: "ended" });
      } else if (op === 2 && latest) {
        latest.child.emitEvent({ type: "error", code: "audio-capture" });
      } else if (op === 3 && latest) {
        latest.child.emit("error", new Error("io"));
      } else if (op === 4) {
        controller.stop();
      } else if (op === 5) {
        if (active) active = false;
        controller.cancel();
      } else if (op === 6 && latest && !latest.exited) {
        latest.exited = true;
        latest.child.emit("exit", 0, null);
      } else if (op === 7) {
        controller.pause((rand() & 1) === 0);
      }
      if ((rand() & 1) === 1) t.mock.timers.tick(500);
    }
    if (active) active = false;
    controller.cancel();
    t.mock.timers.tick(4000);

    for (const item of tracked) {
      if (!item.exited) {
        assert.equal(
          item.child.signals.includes("SIGKILL"),
          true,
          `seed=${seed}: non-exited helper must eventually receive SIGKILL, saw ${JSON.stringify(item.child.signals)}`,
        );
      }
    }
  }
});

test("stdout readline error fails active meeting transcription cleanly, releases occupancy for immediate restart, cancels pending timers, and ignores late old-helper events", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const children: FakeChild[] = [];
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => {
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );

  // 1. Active helper stdout error must not throw, must fail once, kill helper, allow immediate restart,
  //    and isolate the new session from late events on the retired helper.
  assert.equal(controller.start("zh-CN"), true);
  const first = children[0]!;
  first.emitEvent({ type: "interim", start: 0, end: 1.2, text: "partial" });
  assert.doesNotThrow(() => {
    first.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  });
  assert.deepEqual(events, [
    { type: "interim", start: 0, end: 1.2, text: "partial" },
    { type: "error", code: "failed" },
  ]);
  assert.equal(first.killed, true);
  assert.deepEqual(first.signals, ["SIGKILL"]);

  events.length = 0;
  assert.equal(controller.start("zh-CN"), true, "controller occupancy must be released after stdout error");
  const second = children[1]!;
  assert.doesNotThrow(() => {
    first.stdout.emit("error", Object.assign(new Error("late EIO"), { code: "EIO" }));
    first.emit("error", new Error("late child error"));
    first.emitEvent({ type: "ended" });
    first.emit("exit", 1, null);
    first.emit("close", 1, null);
  });
  t.mock.timers.tick(3500);
  assert.deepEqual(events, []);
  second.emitEvent({ type: "line", start: 0, end: 2, text: "fresh" });
  second.emitEvent({ type: "ended" });
  assert.deepEqual(events, [
    { type: "line", start: 0, end: 2, text: "fresh" },
    { type: "ended" },
  ]);

  // 2. Stdout error while stop() fallback timer is pending cancels the 3000ms timer and emits only failed.
  events.length = 0;
  assert.equal(controller.start("zh-CN"), true);
  const stoppingChild = children[2]!;
  controller.stop();
  assert.doesNotThrow(() => {
    stoppingChild.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  });
  t.mock.timers.tick(3500);
  assert.equal(stoppingChild.killed, true);
  assert.deepEqual(stoppingChild.signals, ["SIGKILL"]);
  assert.deepEqual(events, [{ type: "error", code: "failed" }]);

  // 3. Stdout error during the 200ms exit drain window cancels the drain timer and skips SIGKILL on exited helper.
  events.length = 0;
  assert.equal(controller.start("zh-CN"), true);
  const drainingChild = children[3]!;
  drainingChild.emit("exit", 0, null);
  assert.doesNotThrow(() => {
    drainingChild.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  });
  t.mock.timers.tick(500);
  assert.equal(drainingChild.killed, false);
  assert.deepEqual(drainingChild.signals, []);
  assert.deepEqual(events, [{ type: "error", code: "failed" }]);

  // 4. Unterminated buffered stdout line before stdout error is dropped rather than flushed as ended.
  events.length = 0;
  assert.equal(controller.start("zh-CN"), true);
  const partialChild = children[4]!;
  partialChild.stdout.write(JSON.stringify({ type: "ended" }));
  assert.doesNotThrow(() => {
    partialChild.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  });
  assert.deepEqual(events, [{ type: "error", code: "failed" }]);

  // 5. Late stdout error after cancel() must not throw or emit events.
  events.length = 0;
  assert.equal(controller.start("zh-CN"), true);
  const cancelledChild = children[5]!;
  controller.cancel();
  assert.doesNotThrow(() => {
    cancelledChild.stdout.emit("error", Object.assign(new Error("after cancel"), { code: "EIO" }));
  });
  assert.deepEqual(events, []);

  // 6. Synchronous restart from send() and throwing send() on stdout error must not wedge transcription.
  const syncChildren: FakeChild[] = [];
  let restartedInSend = false;
  const syncController = new DesktopMeetingTranscription(
    event => {
      if (event.type === "error" && syncChildren.length === 1) {
        restartedInSend = syncController.start("zh-CN");
      }
    },
    "helper",
    () => {
      const child = new FakeChild();
      syncChildren.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(syncController.start("zh-CN"), true);
  syncChildren[0]!.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  assert.equal(restartedInSend, true, "error listener must be able to synchronously restart meeting transcription");
  assert.equal(syncChildren[0]!.killed, true);
  assert.equal(syncChildren.length, 2);
  syncController.cancel();

  let failSend = true;
  const throwingChildren: FakeChild[] = [];
  const resilient = new DesktopMeetingTranscription(
    () => { if (failSend) throw new Error("renderer gone"); },
    "helper",
    () => {
      const child = new FakeChild();
      throwingChildren.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(resilient.start("zh-CN"), true);
  assert.throws(() => {
    throwingChildren[0]!.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
  }, /renderer gone/);
  assert.equal(throwingChildren[0]!.killed, true);
  failSend = false;
  assert.equal(resilient.start("zh-CN"), true, "throwing send during stdout error must not wedge meeting transcription");
  resilient.cancel();
});

test("destroyed stdout stream fails active meeting transcription cleanly and allows immediate restart", async () => {
  const children: FakeChild[] = [];
  const events: object[] = [];
  const controller = new DesktopMeetingTranscription(
    e => events.push(e),
    "helper",
    () => {
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(controller.start("zh-CN"), true);
  const first = children[0]!;
  first.stdout.destroy(Object.assign(new Error("read EIO"), { code: "EIO" }));
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(events, [{ type: "error", code: "failed" }]);
  assert.equal(first.killed, true);
  assert.deepEqual(first.signals, ["SIGKILL"]);

  assert.equal(controller.start("zh-CN"), true);
  const second = children[1]!;
  second.emitEvent({ type: "ended" });
  assert.deepEqual(events, [
    { type: "error", code: "failed" },
    { type: "ended" },
  ]);
});

test("bounded seeded model-based interleavings preserve invariants across stdout errors, timers, restarts, and retired helpers", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let completedSessions = 0;
  let stdoutErrors = 0;
  let stdoutErrorsWhileStopping = 0;
  let stdoutErrorsDuringExitDrain = 0;
  let restartsAfterStdoutError = 0;
  let lateRetiredStdoutErrors = 0;
  let childErrors = 0;

  interface ActiveModel {
    id: number;
    child: FakeChild;
    exited: boolean;
    exitCode: number | null;
    stopping: boolean;
    stopDeadlineMs: number | null;
    drainDeadlineMs: number | null;
  }

  for (let seed = 1; seed <= 80; seed++) {
    let rng = (seed * 0x9e3779b1) >>> 0;
    const nextInt = (max: number): number => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    let nowMs = 0;
    let nextId = 1;
    let active: ActiveModel | undefined;
    let lastEndedByStdoutError = false;
    const retired: { id: number; child: FakeChild; exited: boolean }[] = [];
    const trace: string[] = [];
    const stepTerminals: object[] = [];
    let stepNonTerminals = 0;
    const spawned: FakeChild[] = [];

    const retireActive = () => {
      if (!active) return;
      retired.push({ id: active.id, child: active.child, exited: active.exited });
      active = undefined;
    };

    const controller = new DesktopMeetingTranscription(
      event => {
        if (event.type === "ended" || event.type === "error") {
          stepTerminals.push(event);
        } else {
          stepNonTerminals += 1;
        }
      },
      "helper",
      () => {
        const child = new FakeChild();
        spawned.push(child);
        return child as unknown as ChildProcessWithoutNullStreams;
      },
      () => true,
    );

    for (let step = 0; step < 24; step++) {
      stepTerminals.length = 0;
      stepNonTerminals = 0;
      const expectedTerminals: object[] = [];
      let op = nextInt(14);
      if (!active && op !== 0 && op !== 11 && op < 12 && nextInt(3) !== 0) op = 0;

      if (op === 0) {
        trace.push(`s${step}:start`);
        const beforeCount = spawned.length;
        const started = controller.start(step % 2 === 0 ? "zh-CN" : "en-US");
        assert.equal(started, !active, `seed=${seed} trace=${trace.join(" -> ")}`);
        if (started) {
          assert.equal(spawned.length, beforeCount + 1);
          active = {
            id: nextId++,
            child: spawned.at(-1)!,
            exited: false,
            exitCode: null,
            stopping: false,
            stopDeadlineMs: null,
            drainDeadlineMs: null,
          };
          if (lastEndedByStdoutError) {
            restartsAfterStdoutError += 1;
            lastEndedByStdoutError = false;
          }
        }
      } else if (op === 1 && active) {
        trace.push(`s${step}:line(${active.id})`);
        active.child.emitEvent({ type: "line", start: step, end: step + 1, text: `l-${step}` });
        assert.equal(stepNonTerminals, 1, `seed=${seed} trace=${trace.join(" -> ")}`);
      } else if (op === 2) {
        trace.push(`s${step}:stop`);
        controller.stop();
        if (active && active.stopDeadlineMs === null) {
          active.stopping = true;
          active.stopDeadlineMs = nowMs + 3000;
        }
      } else if (op === 3) {
        trace.push(`s${step}:cancel`);
        controller.cancel();
        if (active) {
          lastEndedByStdoutError = false;
          retireActive();
        }
      } else if (op === 4) {
        trace.push(`s${step}:pause`);
        controller.pause((step & 1) === 0);
      } else if (op === 5 && active) {
        trace.push(`s${step}:ended(${active.id})`);
        active.child.emitEvent({ type: "ended" });
        expectedTerminals.push({ type: "ended" });
        completedSessions += 1;
        lastEndedByStdoutError = false;
        retireActive();
      } else if (op === 6 && active) {
        trace.push(`s${step}:jsonErr(${active.id})`);
        active.child.emitEvent({ type: "error", code: "audio-capture" });
        expectedTerminals.push({ type: "error", code: "audio-capture" });
        completedSessions += 1;
        lastEndedByStdoutError = false;
        retireActive();
      } else if (op === 7 && active) {
        const target = active;
        trace.push(`s${step}:stdoutErr(${target.id},stopping=${target.stopping},exited=${target.exited})`);
        stdoutErrors += 1;
        if (target.stopping) stdoutErrorsWhileStopping += 1;
        if (target.drainDeadlineMs !== null) stdoutErrorsDuringExitDrain += 1;
        assert.doesNotThrow(() => {
          target.child.stdout.emit("error", Object.assign(new Error("read EIO"), { code: "EIO" }));
        }, `seed=${seed} trace=${trace.join(" -> ")}`);
        expectedTerminals.push({ type: "error", code: "failed" });
        completedSessions += 1;
        if (!target.exited) {
          assert.equal(target.child.signals.includes("SIGKILL"), true, `seed=${seed} trace=${trace.join(" -> ")}`);
        } else {
          assert.equal(target.child.signals.includes("SIGKILL"), false, `seed=${seed} trace=${trace.join(" -> ")}`);
        }
        lastEndedByStdoutError = true;
        retireActive();
      } else if (op === 8 && active) {
        const target = active;
        trace.push(`s${step}:childErr(${target.id})`);
        childErrors += 1;
        target.child.emit("error", new Error("pipe broken"));
        expectedTerminals.push({ type: "error", code: "failed" });
        completedSessions += 1;
        if (!target.exited) {
          assert.equal(target.child.signals.includes("SIGKILL"), true, `seed=${seed} trace=${trace.join(" -> ")}`);
        }
        lastEndedByStdoutError = false;
        retireActive();
      } else if (op === 9 && active) {
        const code = nextInt(2);
        trace.push(`s${step}:exit(${active.id},${code})`);
        active.child.emit("exit", code, null);
        active.exited = true;
        active.exitCode = code;
        if (active.drainDeadlineMs === null) {
          active.drainDeadlineMs = nowMs + 200;
        }
      } else if (op === 10 && active) {
        const code = nextInt(2);
        trace.push(`s${step}:close(${active.id},${code})`);
        active.exited = true;
        if (active.exitCode === null) active.exitCode = code;
        const expected = active.stopping || active.exitCode === 0
          ? { type: "ended" }
          : { type: "error", code: "failed" };
        active.child.emit("close", code, null);
        expectedTerminals.push(expected);
        completedSessions += 1;
        lastEndedByStdoutError = false;
        retireActive();
      } else if (op === 11) {
        const durations = [100, 250, 3100] as const;
        const dt = durations[nextInt(durations.length)]!;
        trace.push(`s${step}:tick(${dt})`);
        const targetMs = nowMs + dt;
        if (active) {
          const stopAt = active.stopDeadlineMs;
          const drainAt = active.drainDeadlineMs;
          const earliest = stopAt !== null && drainAt !== null
            ? Math.min(stopAt, drainAt)
            : (stopAt ?? drainAt);
          if (earliest !== null && earliest <= targetMs) {
            const expected = drainAt !== null && (stopAt === null || drainAt <= stopAt)
              ? (active.stopping || active.exitCode === 0
                ? { type: "ended" }
                : { type: "error", code: "failed" })
              : { type: "ended" };
            expectedTerminals.push(expected);
            completedSessions += 1;
            lastEndedByStdoutError = false;
            retireActive();
          }
        }
        t.mock.timers.tick(dt);
        nowMs = targetMs;
      } else if (op >= 12 && retired.length > 0) {
        const item = retired[nextInt(retired.length)]!;
        const lateKind = nextInt(6);
        trace.push(`s${step}:late(${item.id},k=${lateKind})`);
        assert.doesNotThrow(() => {
          if (lateKind === 0) {
            lateRetiredStdoutErrors += 1;
            item.child.stdout.emit("error", Object.assign(new Error("late EIO"), { code: "EIO" }));
          } else if (lateKind === 1) {
            item.child.emit("error", new Error("late child err"));
          } else if (lateKind === 2) {
            item.exited = true;
            item.child.emit("exit", 1, null);
          } else if (lateKind === 3) {
            item.exited = true;
            item.child.emit("close", 1, null);
          } else if (lateKind === 4) {
            item.child.emitEvent({ type: "ended" });
          } else {
            item.child.emitEvent({ type: "error", code: "unavailable" });
          }
        }, `seed=${seed} trace=${trace.join(" -> ")}`);
        assert.equal(stepNonTerminals, 0, `seed=${seed} trace=${trace.join(" -> ")}`);
      }

      assert.deepEqual(
        stepTerminals,
        expectedTerminals,
        `seed=${seed} trace=${trace.join(" -> ")}`,
      );
    }

    controller.cancel();
    if (active) retireActive();
    t.mock.timers.tick(4000);
    for (const item of retired) {
      if (!item.exited) {
        assert.equal(
          item.child.signals.includes("SIGKILL"),
          true,
          `seed=${seed} child=${item.id} trace=${trace.join(" -> ")}: non-exited retired helper must receive SIGKILL, saw ${JSON.stringify(item.child.signals)}`,
        );
      }
    }
  }

  assert.ok(completedSessions >= 100, `expected >=100 completed sessions, got ${completedSessions}`);
  assert.ok(stdoutErrors >= 20, `expected >=20 active stdout errors, got ${stdoutErrors}`);
  assert.ok(stdoutErrorsWhileStopping >= 3, `expected >=3 stdout errors while stopping, got ${stdoutErrorsWhileStopping}`);
  assert.ok(stdoutErrorsDuringExitDrain >= 3, `expected >=3 stdout errors during exit drain, got ${stdoutErrorsDuringExitDrain}`);
  assert.ok(restartsAfterStdoutError >= 15, `expected >=15 restarts after stdout error, got ${restartsAfterStdoutError}`);
  assert.ok(lateRetiredStdoutErrors >= 15, `expected >=15 late retired stdout errors, got ${lateRetiredStdoutErrors}`);
  assert.ok(childErrors >= 15, `expected >=15 active child errors, got ${childErrors}`);
});

const hasSwift = process.platform === "darwin" && spawnSync("xcrun", ["--find", "swiftc"], { stdio: "ignore" }).status === 0;

// Neither command needs a microphone or a privacy permission, so this runs on any Mac with Apple's toolchain.
test("the native helper reports failures and stops from its main queue without crashing", { skip: !hasSwift }, () => {
  const dir = mkdtempSync(join(tmpdir(), "persona-meeting-helper-"));
  try {
    const helper = join(dir, "helper");
    const build = spawnSync("xcrun", ["swiftc", "-Onone", join(import.meta.dirname, "..", "..", "native", "macos-meeting-transcribe.swift"), "-o", helper], { encoding: "utf8" });
    assert.equal(build.status, 0, build.stderr);
    const run = (command: string) => {
      const result = spawnSync(helper, [], { input: `${command}\n`, encoding: "utf8", timeout: 20_000 });
      const events = result.stdout.trim().split("\n").filter(Boolean).map(line => JSON.parse(line) as { type: string; code?: string });
      return { status: result.status, signal: result.signal, events: events.map(({ type, code }) => (code ? { type, code } : { type })) };
    };
    assert.deepEqual(run(`file ${join(dir, "missing.wav")}`), { status: 0, signal: null, events: [{ type: "error", code: "unavailable" }] });
    assert.deepEqual(run("stop"), { status: 0, signal: null, events: [{ type: "ended" }] });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
