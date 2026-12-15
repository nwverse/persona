// @vitest-environment jsdom
// Settings › Labs "Subagent switcher bar" (#33014): browser-local trial, off by default, lossless rollback.
import { afterEach, expect, it, vi } from "vitest";
import { parseDocument } from "./configuration/contract";
import { SUBAGENT_SWITCHER_LAB_KEY as READ_KEY, subagentSwitcherLab } from "./labs";
import { SUBAGENT_SWITCHER_LAB_KEY, subagentSwitcherLabsSource } from "./labs-subagent-switcher";

afterEach(() => localStorage.clear());

it("keeps the Labs writer and chat reader storage keys identical", () => {
  expect(SUBAGENT_SWITCHER_LAB_KEY).toBe(READ_KEY);
});

it("offers a browser-local trial that starts off and can be saved and reset", async () => {
  const source = subagentSwitcherLabsSource();
  const { doc } = parseDocument(await source.read());
  expect(doc.values.enabled).toBe(false);
  expect(subagentSwitcherLab()).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false, kind: "toggle" });
  expect(doc.groups[0].fields[0].details).toHaveLength(3);

  const listener = vi.fn();
  const unsubscribe = source.subscribe?.(listener);
  try {
    const { doc: enabled } = parseDocument(await source.update({ ...doc, changes: { enabled: true } }));
    expect(enabled.values.enabled).toBe(true);
    expect(subagentSwitcherLab()).toBe(true);
    expect(localStorage.getItem(SUBAGENT_SWITCHER_LAB_KEY)).toBe("1");
    expect(listener).toHaveBeenCalledTimes(1);

    window.dispatchEvent(new StorageEvent("storage", { key: SUBAGENT_SWITCHER_LAB_KEY }));
    expect(listener).toHaveBeenCalledTimes(2);

    const { doc: reset } = parseDocument(await source.update({ ...enabled, reset: ["enabled"] }));
    expect(reset.values.enabled).toBe(false);
    expect(subagentSwitcherLab()).toBe(false);
    expect(localStorage.getItem(SUBAGENT_SWITCHER_LAB_KEY)).toBeNull();
  } finally {
    unsubscribe?.();
  }
});
