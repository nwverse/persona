// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import {
  maskUsageAccountText,
  setUsageAccountsHidden,
  USAGE_HIDE_ACCOUNTS_KEY,
  usageAccountMaskParts,
  usageAccountShortPrefix,
  usageAccountsHidden,
} from "./usage-account-mask";

describe("usage-account-mask", () => {
  beforeEach(async () => {
    localStorage.clear();
    await initI18n("en");
  });

  afterEach(async () => {
    localStorage.clear();
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("masks plain emails, keeping at most two characters before @ and hiding length and domain", () => {
    expect(usageAccountMaskParts("alice@example.com", false)).toEqual([
      { kind: "text", text: "alice@example.com" },
    ]);
    expect(usageAccountMaskParts("alice@example.com", true)).toEqual([
      { kind: "masked", prefix: "al" },
    ]);
    expect(usageAccountMaskParts("a@b.co", true)).toEqual([
      { kind: "masked", prefix: "a" },
    ]);
    expect(usageAccountMaskParts("very.long.account.name+tag@sub.company.example.org", true)).toEqual([
      { kind: "masked", prefix: "ve" },
    ]);
  });

  it("masks email titles and emails embedded inside aliases while preserving surrounding text", () => {
    expect(usageAccountMaskParts("Work (alice@example.com)", true)).toEqual([
      { kind: "text", text: "Work (" },
      { kind: "masked", prefix: "al" },
      { kind: "text", text: ")" },
    ]);
    expect(usageAccountMaskParts("主账号（bob.work@example.org）", true)).toEqual([
      { kind: "text", text: "主账号（" },
      { kind: "masked", prefix: "bo" },
      { kind: "text", text: "）" },
    ]);
    expect(usageAccountMaskParts("Claude · a@one.io / charlie@two.net", true)).toEqual([
      { kind: "text", text: "Claude · " },
      { kind: "masked", prefix: "a" },
      { kind: "text", text: " / " },
      { kind: "masked", prefix: "ch" },
    ]);
  });

  it("leaves non-email labels, aliases, plans, launcher IDs, and computer names untouched", () => {
    for (const label of ["Claude Max 2", "Team", "Google AI Ultra", "agy@work", "Studio Mac", "Computer"]) {
      expect(usageAccountMaskParts(label, true)).toEqual([{ kind: "text", text: label }]);
      expect(maskUsageAccountText(label, true)).toBe(label);
    }
  });

  it("replaces emails with readable localized text for tooltips and aria labels", async () => {
    expect(maskUsageAccountText("alice@example.com", true)).toBe("Account hidden");
    expect(maskUsageAccountText("Work (alice@example.com)", true)).toBe("Work (Account hidden)");
    expect(maskUsageAccountText("alice@example.com", false)).toBe("alice@example.com");

    await initI18n("zh-Hans");
    expect(maskUsageAccountText("alice@example.com", true)).toBe("账号已隐藏");
    expect(maskUsageAccountText("主账号（alice@example.com）", true)).toBe("主账号（账号已隐藏）");

    await initI18n("ja");
    expect(maskUsageAccountText("alice@example.com", true)).toBe("アカウント非表示");
  });

  it("extracts a short non-leaking prefix for dense collision tags", () => {
    expect(usageAccountShortPrefix("alice@example.com")).toBe("al");
    expect(usageAccountShortPrefix("a@example.com")).toBe("a");
    expect(usageAccountShortPrefix("Claude Max 2")).toBe("Claude Max 2");
  });

  it("persists local toggle state in localStorage and broadcasts storage events", () => {
    const onStorage = vi.fn();
    addEventListener("storage", onStorage);
    try {
      expect(usageAccountsHidden()).toBe(false);
      setUsageAccountsHidden(true);
      expect(usageAccountsHidden()).toBe(true);
      expect(localStorage.getItem(USAGE_HIDE_ACCOUNTS_KEY)).toBe("1");
      expect(onStorage).toHaveBeenCalledTimes(1);

      setUsageAccountsHidden(false);
      expect(usageAccountsHidden()).toBe(false);
      expect(localStorage.getItem(USAGE_HIDE_ACCOUNTS_KEY)).toBeNull();
      expect(onStorage).toHaveBeenCalledTimes(2);
    } finally {
      removeEventListener("storage", onStorage);
    }
  });
});
