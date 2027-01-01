// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { followUpAnswer, SupervisionFollowUpRows, type SupervisionFollowUpPatch, type SupervisionFollowUpState } from "./SupervisionFollowUpRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let saved: SupervisionFollowUpPatch[];

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  saved = [];
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const render = (info: SupervisionFollowUpState | null, props: { disabled?: boolean; messagesOff?: boolean } = {}) =>
  act(() => root.render(<SupervisionFollowUpRows info={info} {...props} onSave={(patch) => { saved.push(patch); }} />));
const row = (anchor: string) => host.querySelector(`[data-settings-row="${anchor}"]`);
const pick = (anchor: string) => row(anchor)!.querySelector("select")!;
const choose = (select: HTMLSelectElement, value: string) => act(() => {
  select.value = value;
  select.dispatchEvent(new Event("change", { bubbles: true }));
});

describe("how often and how closely to follow up", () => {
  it("saves each choice by its name", () => {
    render({ supervision_frequency: "immediate", supervision_interval_minutes: 0, supervision_intensity: "standard" });
    expect([...pick("supervision-frequency").options].map((o) => o.value)).toEqual(["immediate", "every_10", "every_30", "every_60", "custom"]);
    expect([...pick("supervision-intensity").options].map((o) => o.value)).toEqual(["light", "standard", "close"]);
    expect(row("supervision-interval-minutes")).toBeNull();
    choose(pick("supervision-frequency"), "every_30");
    choose(pick("supervision-intensity"), "light");
    expect(saved).toEqual([{ supervision_frequency: "every_30" }, { supervision_intensity: "light" }]);
  });

  it("edits the minutes under Custom", () => {
    render({ supervision_frequency: "every_10", supervision_interval_minutes: 10 });
    choose(pick("supervision-frequency"), "custom");
    expect(saved).toEqual([{ supervision_interval_minutes: 20 }]);
    render({ supervision_frequency: "custom", supervision_interval_minutes: 20 });
    const input = row("supervision-interval-minutes")!.querySelector("input")!;
    const enter = (value: string) => act(() => {
      input.focus();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.blur();
    });
    enter("0"); // as it happens is a choice of its own
    enter("1441");
    enter("45");
    expect(saved.slice(1)).toEqual([{ supervision_interval_minutes: 45 }]);
  });

  it("shows older digest settings as Custom without minutes of its own", () => {
    render({ supervision_frequency: "custom", supervision_interval_minutes: 0, supervision_intensity: "custom" });
    expect(pick("supervision-frequency").value).toBe("custom");
    expect(row("supervision-interval-minutes")).toBeNull();
    expect(pick("supervision-intensity").selectedOptions[0].disabled).toBe(true);
  });

  it("says that neither has an effect while automatic messages are off", () => {
    render({ supervision_frequency: "every_30", supervision_interval_minutes: 30, supervision_intensity: "custom" }, { messagesOff: true });
    const note = t("settings-assistantsettings.follow_up_off_hint");
    expect(row("supervision-frequency")!.textContent).toContain(note);
    expect(row("supervision-intensity")!.textContent).toContain(note);
  });

  it("is not shown for a hub without the settings", () => {
    render({});
    expect(host.textContent).toBe("");
    render(null);
    expect(host.textContent).toBe("");
  });

  it("takes over what a choice changes beside itself", () => {
    expect(followUpAnswer({ supervision_frequency: "every_30", supervision_interval_minutes: 30, supervision_digest_enabled: false, notes: "x" }))
      .toEqual({ supervision_frequency: "every_30", supervision_interval_minutes: 30, supervision_digest_enabled: false });
  });
});
