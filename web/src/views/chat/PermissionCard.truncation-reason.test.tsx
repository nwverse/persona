// @vitest-environment jsdom
// Preview truncation reasons are server enum codes; the card shows plain-language copy in every locale and never
// echoes an unknown or empty code to the owner.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { PermissionCard, truncationReasonLabel } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const base: Interaction = {
  id: "ix_truncation", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
  outward_write: true, summary: "Send the update",
};
const LOCALES = ["en", "zh-Hans", "ja"] as const;
const REASONS = ["transport_cap", "preview_cap", "summary_cap", "card_cap"] as const;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function draw(locale: (typeof LOCALES)[number], reason: string | undefined) {
  await initI18n(locale);
  const ix: Interaction = {
    ...base,
    message_preview: { body: "prefix", truncated: true, truncation_reason: reason, original_runes: 120 },
  };
  await act(async () => root.render(<PermissionCard ix={ix} />));
  await act(async () => { await vi.dynamicImportSettled(); });
  return host.querySelector<HTMLElement>("[data-message-preview-truncated-note]")!;
}

describe("localized preview truncation reasons", () => {
  for (const locale of LOCALES) {
    it(`renders plain-language reasons in ${locale} and never the raw code`, async () => {
      for (const reason of REASONS) {
        const note = await draw(locale, reason);
        const key = `approval-action.message_preview_truncated_reason_${reason}`;
        const expected = t(key);
        expect(expected).not.toBe(key);
        expect(note.textContent).toContain(expected);
        expect(note.textContent).not.toContain(reason);
        expect(note.getAttribute("data-message-preview-truncation-reason")).toBe(reason);
      }
    });

    it(`falls back to the unknown label in ${locale} for unknown and empty reasons`, async () => {
      await initI18n(locale);
      const unknown = t("approval-action.message_preview_truncated_reason_unknown");
      expect(unknown).not.toBe("approval-action.message_preview_truncated_reason_unknown");
      for (const reason of ["future_cap", "transport_cap_v2", "", "  ", undefined]) {
        const note = await draw(locale, reason);
        expect(note.textContent).toContain(unknown);
        if (reason && reason.trim()) expect(note.textContent).not.toContain(reason.trim());
      }
    });
  }

  it("localizes metadata while the complete editable draft keeps Allow available", async () => {
    await initI18n("zh-Hans");
    const ix: Interaction = {
      ...base,
      editable_text: "完整草稿",
      message_preview: { body: "cut prefix", truncated: true, truncation_reason: "summary_cap", original_runes: 300 },
    };
    await act(async () => root.render(<PermissionCard ix={ix} />));
    await act(async () => { await vi.dynamicImportSettled(); });
    const note = host.querySelector<HTMLElement>("[data-message-preview-truncated-note]")!;
    expect(note.textContent).toContain(t("approval-action.message_preview_truncated_reason_summary_cap"));
    expect(note.textContent).not.toContain("summary_cap");
  });

  it("maps the four documented reasons and falls back for unknown or empty values", async () => {
    await initI18n("en");
    for (const reason of REASONS) {
      expect(truncationReasonLabel(reason)).toBe(t(`approval-action.message_preview_truncated_reason_${reason}`));
    }
    for (const reason of [null, undefined, "", "  ", "future_cap", "transport_cap_v2"]) {
      expect(truncationReasonLabel(reason)).toBe(t("approval-action.message_preview_truncated_reason_unknown"));
    }
  });
});
