import { AT, expect, MACHINE, MAIN_ID, test } from "./fixtures/mock-hub";

for (const theme of ["light", "dark"] as const) {
  test(`shared reading and code presets leave chrome and sizes alone (${theme})`, async ({ openApp }) => {
    const fonts = { sans: { preset: "default" }, mono: { preset: "default" } };
    const writes: unknown[] = [];
    const page = await openApp({
      path: "/settings?tab=appearance", theme,
      apiOverride: (path, request) => {
        if (path === "/settings/web-fonts") {
          if (request.method() === "PUT") {
            const update = request.postDataJSON();
            writes.push(update);
            Object.assign(fonts, update);
          }
          return fonts;
        }
        if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return {
          items: [
            { id: "u1", seq: 1, role: "user", kind: "text", text: "示例 Example", ts: AT },
            { id: "a1", seq: 2, role: "assistant", kind: "text", ts: AT,
              text: "## 标题 Heading\n\n中文 English `inline()`\n\n- 列表 List\n\n> 引用 Quote\n\n| Key | Value |\n| --- | --- |\n| 中文 | English |\n\n```js\nconst answer = 42;\n```" },
          ], has_more: false,
        };
      },
    });
    const row = page.locator('[data-settings-row="font"]');
    const sans = row.getByRole("combobox", { name: "Interface font" });
    const mono = row.getByRole("combobox", { name: "Code font" });
    await expect(row.getByRole("combobox")).toHaveCount(2);
    const preview = row.locator("[data-font-preview]");
    const faces = () => Promise.all(["[data-font-preview-interface]", "p", "p code", "pre code"].map(
      (selector) => preview.locator(selector).evaluate((el) => [getComputedStyle(el).fontFamily, getComputedStyle(el).fontSize])));
    const before = await faces();
    expect(before[1][0]).not.toContain("Songti");
    expect(before[2][0]).toContain("JetBrains Mono");
    await sans.selectOption({ label: "Serif body text" });
    await expect(sans).toBeEnabled();
    expect((await faces()).slice(2)).toEqual(before.slice(2));
    await mono.selectOption({ label: "Google Sans Code" });
    await expect(mono).toBeEnabled();
    expect(writes).toEqual([{ sans: { preset: "serif" } }, { mono: { preset: "googleSansCode" } }]);
    const after = await faces();
    expect(after[0]).toEqual(before[0]);
    expect(after.map((r) => r[1])).toEqual(before.map((r) => r[1]));
    expect(after[1][0]).toBe('"Times New Roman", Times, "Songti SC", "Source Han Serif SC", "Noto Serif CJK SC", SimSun, serif');
    for (const [family] of after.slice(2)) expect(family).toMatch(/^"Google Sans Code", "JetBrains Mono"/);
    // Start with no cached pair: the shared preferences must restore both selectors.
    await page.evaluate(() => localStorage.removeItem("persona.font"));
    await page.reload();
    await expect(sans).toHaveValue("serif");
    await expect(mono).toHaveValue("googleSansCode");
    await page.goto(`/s/${MACHINE.id}/${MAIN_ID}`);
    await expect(page.locator("[data-bubble-text]").first()).toHaveCSS("font-family", after[1][0]);
    const reply = page.locator(".prose-j").filter({ hasText: "inline()" }).first();
    for (const selector of ["p", "li", "blockquote", "blockquote p", "td"]) {
      await expect(page.locator(`.prose-j ${selector}`).first()).toHaveCSS("font-family", after[1][0]);
    }
    for (const selector of ["h2", "th"]) {
      await expect(page.locator(`.prose-j ${selector}`).first()).toHaveCSS("font-family", before[0][0]);
    }
    await expect(reply.locator('p code[role="button"]')).toHaveCSS("font-family", after[2][0]);
    await expect(page.locator(".prose-j pre code").first()).toHaveCSS("font-family", after[3][0]);
    await expect(page.locator("[data-code-copy]").first()).toHaveCSS("font-family", before[0][0]);
    await page.goto("/settings?tab=appearance");
    await sans.selectOption("default");
    await expect(sans).toBeEnabled();
    await expect(mono).toHaveValue("googleSansCode");
    await mono.selectOption("default");
    await expect(mono).toBeEnabled();
    expect(await faces()).toEqual(before);
  });
}
