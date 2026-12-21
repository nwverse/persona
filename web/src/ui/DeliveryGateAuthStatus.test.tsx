// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { initI18n, t } from "../i18n";
import enCatalog from "../i18n/locales/en/settings-assistantsettings.json";
import jaCatalog from "../i18n/locales/ja/settings-assistantsettings.json";
import zhCatalog from "../i18n/locales/zh-Hans/settings-assistantsettings.json";
import type { GitHubAuthStatus } from "../lib/types";
import { DeliveryGateAuthStatus } from "./DeliveryGateAuthStatus";

const CASES = [
  ["extension_connected", "ready"],
  ["env_token", "ready"],
  ["token_file", "ready"],
  ["cli_authenticated", "ready"],
  ["custom_base", "ready"],
  ["forge_override", "ready"],
  ["cli_not_found", "missing"],
  ["cli_shadowed", "missing"],
  ["cli_not_authenticated", "missing"],
  ["cli_override_missing", "missing"],
  ["cli_override_not_github_cli", "missing"],
  ["token_file_unreadable", "error"],
  ["cli_probe_timeout", "error"],
  ["cli_probe_failed", "error"],
] as const;
const CATALOGS: Record<string, Record<string, string>> = { en: enCatalog, "zh-Hans": zhCatalog, ja: jaCatalog };
const UNKNOWN_KEY = "delivery_gate_github_auth_reason_unknown";

function render(state: GitHubAuthStatus["state"], reason: string): string {
  return renderToStaticMarkup(
    <DeliveryGateAuthStatus deliveryGate="merged" authStatus={{ state, reason }} githubAuthHref="/settings" />,
  );
}

describe("DeliveryGateAuthStatus", { timeout: 60_000 }, () => {
  it("renders all 14 stable reasons in three languages and keeps ready compact", async () => {
    for (const [lang, catalog] of Object.entries(CATALOGS)) {
      await initI18n(lang as "en" | "zh-Hans" | "ja");
      for (const [code, state] of CASES) {
        const key = `delivery_gate_github_auth_reason_${code}`;
        const localized = catalog[key];
        expect(localized, `${lang}.${key}`).toBeTypeOf("string");
        expect(t(`settings-assistantsettings.${key}`)).toBe(localized);
        const html = render(state, code);
        expect(html).not.toContain(`>${code}<`);
        if (state === "ready") {
          expect(html).toContain(t("settings-assistantsettings.delivery_gate_github_auth_ready"));
          expect(html).not.toMatch(/<p(?:\s|>)/);
          expect(html).not.toContain(localized);
        } else {
          expect(html).toContain(localized);
        }
      }
    }
  });

  it("uses a localized unknown fallback without leaking the future wire code", async () => {
    for (const [lang, catalog] of Object.entries(CATALOGS)) {
      await initI18n(lang as "en" | "zh-Hans" | "ja");
      for (const state of ["missing", "error"] as const) {
        const html = render(state, "  future_reason\n");
        expect(html).toContain(catalog[UNKNOWN_KEY]);
        expect(html).not.toContain("future_reason");
      }
    }
  });

  it("does not render an empty reason line for empty or whitespace values", async () => {
    await initI18n("en");
    for (const state of ["missing", "error"] as const) {
      for (const reason of ["", "  ", " \t\n "]) {
        const html = render(state, reason);
        expect(html.match(/<p(?:\s|>)/g)).toHaveLength(2);
        expect(html).not.toContain(enCatalog[UNKNOWN_KEY]);
      }
    }
  });
});
