// Vitest setup (vite.config.ts): settle any dynamic imports already in flight
// before a test file's worker environment and RPC channel tear down.
//
// Components that start a dynamic import in an effect (such as
// UsageUnconnectedLoader's `import("./UsageUnconnected")`) cannot cancel the
// module fetch on unmount. When a test file finishes while a lazy import chain
// is still loading, Vitest's worker `finally` awaits `rpcDone()` only for the
// RPC calls already pending at that instant, then runs `rpc.$rejectPendingCalls()`.
// Any transitive dependency fetch started while `rpcDone()` was waiting rejects
// with `EnvironmentTeardownError`, failing the whole test run even though every
// test passed.
//
// Registered first in `test.setupFiles` so Vitest's LIFO `afterAll` stack runs
// this hook last — after each test file's own `afterAll` hooks and right before
// teardown. `vi.dynamicImportSettled()` uses Vitest's safe real `setTimeout`
// (unaffected by `vi.useFakeTimers()`), tracks in-flight RPC fetches across
// `vi.resetModules()` via `resolvingModules`, does not block on never-resolving
// manual `vi.mock()` factories, and is bounded by Vitest's `hookTimeout`.
import { afterAll, vi } from "vitest";

afterAll(async () => {
  await vi.dynamicImportSettled();
});
