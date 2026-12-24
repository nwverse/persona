import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { formatOkrDelta, formatOkrValue } from "../modules/task-workspace/direction-okr/okr-model";
import { chartSVG, type Chart } from "./pptx";

// Numbers are worded in the interface language (formatLocale), not in the system's and not in one fixed language (#40546).

const big: Chart = { kind: "col", cats: ["a", "b"], series: [{ name: "s", values: [20000, 40000], color: "#000000" }] };
/** The texts a chart draws: its axis ticks, categories and legend. */
const texts = (svg: string) => [...svg.matchAll(/<text[^>]*>([^<]*)<\/text>/g)].map((m) => m[1]);

/** The interface in `lang` on a system set to `system`. */
async function use(lang: string, system: string) {
  vi.spyOn(navigator, "languages", "get").mockReturnValue([system]);
  await initI18n(lang);
}

describe("numbers in the interface language", () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("draws a slide chart's large axis values in English when the interface is English", async () => {
    await use("en", "en-US");
    const ticks = texts(chartSVG(big, 400, 300));
    expect(ticks).toContain("40K");
    expect(ticks.join(" ")).not.toMatch(/万/);
  });

  it("keeps 万 on the chart when the interface is Chinese", async () => {
    await use("zh-Hans", "zh-CN");
    expect(texts(chartSVG(big, 400, 300))).toContain("4万");
  });

  it("draws the chart in Japanese when the interface is Japanese", async () => {
    await use("ja", "ja-JP");
    expect(texts(chartSVG(big, 400, 300))).toContain("4万");
  });

  it("groups an OKR value as the interface language does, on a system in another language", async () => {
    await use("en", "de-DE");
    expect(formatOkrValue(1234567)).toBe("1,234,567");
    expect(formatOkrValue(12.5, "ms")).toBe("12.5 ms");
    expect(formatOkrDelta(-1234.5)).toBe("−1,235");
  });

  it("keeps the system's region when it is in the interface language", async () => {
    await use("en", "en-IN");
    expect(formatOkrValue(1234567)).toBe("12,34,567");
  });
});
