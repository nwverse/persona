// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { parseDocument } from "./configuration/contract";
import { uiLabStorageKey } from "./labs-catalog";
import { frontLaneLabsSource } from "./labs-front-lane";

afterEach(() => localStorage.clear());

it("starts off by default and persists and resets locally when no manager is passed", async () => {
  const key = uiLabStorageKey("front_lane");
  const source = frontLaneLabsSource();
  const { doc } = parseDocument(await source.read());
  expect(doc.values.front_lane).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false, kind: "toggle" });
  expect(doc.groups[0].fields[0].details).toHaveLength(3);

  const listener = vi.fn();
  const unsubscribe = source.subscribe?.(listener);
  try {
    const { doc: enabled } = parseDocument(await source.update({ ...doc, changes: { front_lane: true } }));
    expect(enabled.values.front_lane).toBe(true);
    expect(localStorage.getItem(key)).toBe("1");
    expect(listener).toHaveBeenCalledTimes(1);

    const { doc: resetDoc } = parseDocument(await source.update({ ...enabled, reset: ["front_lane"] }));
    expect(resetDoc.values.front_lane).toBe(false);
    expect(localStorage.getItem(key)).toBeNull();
  } finally {
    unsubscribe?.();
  }
});
