import { describe, expect, it } from "vitest";
import en from "./locales/en/settings-labs.json";
import ja from "./locales/ja/settings-labs.json";
import zhHans from "./locales/zh-Hans/settings-labs.json";

const locales = { en, ja, "zh-Hans": zhHans };
const webOnlyScope = {
  en: /\bWeb app only\b/i,
  ja: /ウェブ版.*のみ/,
  "zh-Hans": /仅适用于.*网页版/,
};

describe("Settings › Labs copy", () => {
  it.each(Object.entries(locales))("%s keeps tracking IDs and priority jargon out of user-facing copy", (_language, copy) => {
    const text = Object.values(copy).join("\n");
    expect(text).not.toMatch(/#\d{2,}|\bP0\b|tracked in|跟踪议题|追跡イシュー/);
  });

  it.each(Object.entries(locales))("%s scopes integrations_v2 to Web only", (language, copy) => {
    expect(copy.integrations_v2_scope).toMatch(webOnlyScope[language as keyof typeof webOnlyScope]);
    expect(copy.integrations_v2_scope).not.toMatch(/\bdevices\b|所有设备|デバイス/);
  });
});
