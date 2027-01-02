// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { type ConfigurationDocument } from "./configuration/contract";
import { REMOTE_NAVIGATION_KEY, remoteNavigationLab } from "./remote-navigation";
import { remoteNavigationLabsSource } from "./labs-remote-navigation";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.removeItem(REMOTE_NAVIGATION_KEY);
});

it("keeps the remote control mode off until enabled in this browser and supports reset", async () => {
  const source = remoteNavigationLabsSource();
  const changed = vi.fn();
  const unsubscribe = source.subscribe!(changed);
  try {
    const doc = await source.read() as ConfigurationDocument;
    expect(doc.title).toBe(t("settings-labs.area_remote"));
    expect(doc.groups[0].fields[0]).toMatchObject({
      id: "remote_navigation", kind: "toggle", default: false,
      details: [{ description: t("settings-labs.scope_browser") }, { title: t("settings-labs.activation") }, { title: t("settings-labs.rollback") }],
    });
    expect(doc.values.remote_navigation).toBe(false);
    const { id, schema_version, revision } = doc;
    const on = await source.update({ id, schema_version, revision, changes: { remote_navigation: true } }) as ConfigurationDocument;
    expect(remoteNavigationLab()).toBe(true);
    expect(localStorage.getItem("persona.labs.remote_navigation")).toBe("1");
    expect(changed).toHaveBeenCalledOnce();
    await source.update({ id, schema_version, revision: on.revision, reset: ["remote_navigation"] });
    expect(remoteNavigationLab()).toBe(false);
    expect(localStorage.getItem(REMOTE_NAVIGATION_KEY)).toBeNull();
    window.dispatchEvent(new StorageEvent("storage", { key: REMOTE_NAVIGATION_KEY }));
    expect(changed).toHaveBeenCalledTimes(3);
  } finally {
    unsubscribe();
  }
});

it("fails closed when browser storage cannot be read", () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("Storage blocked"); });
  expect(remoteNavigationLab()).toBe(false);
});
