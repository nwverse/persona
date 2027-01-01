/// <reference types="node" />
// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const toastMock = vi.hoisted(() => ({ calls: [] as Array<{ text: string; tone?: string }> }));
vi.mock("../../ui/atoms", async (original) => ({
  ...await original<typeof import("../../ui/atoms")>(),
  toast: (text: string, tone?: string) => { toastMock.calls.push({ text, tone }); },
}));

import { connectModuleHub, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import {
  normalizePolicy,
  permissionPolicyEqual,
  permissionPolicyEscalates,
  previewPresetPolicy,
  type PermissionMigrationView,
  type PermissionPolicyProjection,
  type PermissionPreset,
} from "../../lib/permission-policy";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import { PermissionsPage } from "./PermissionsPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 12) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function projectionOf(preset: PermissionPreset): PermissionPolicyProjection {
  if (preset === "custom") {
    return { preset: "custom", ...previewPresetPolicy("developer_velocity") };
  }
  return { preset, ...previewPresetPolicy(preset) };
}

function resolvePolicy(raw: unknown): PermissionPolicyProjection {
  const patch = raw as Record<string, unknown>;
  if (patch && typeof patch === "object" && typeof patch.preset === "string") {
    const preset = patch.preset as PermissionPreset;
    return projectionOf(preset);
  }
  const normalized = normalizePolicy(patch as never);
  const matched = (["strict_control", "developer_velocity", "full_custody"] as const)
    .find((preset) => permissionPolicyEqual(normalized, previewPresetPolicy(preset))) ?? "custom";
  return { preset: matched, ...normalized };
}

const explicitMigration: PermissionMigrationView = {
  source: "explicit_policy",
  legacy_mixed: false,
  reconciliation_required: false,
};

const modelConfig = {
  default_permission_mode: "default",
  permission_tier: "default",
  providers: [{ id: "claude-main", name: "Claude", kind: "launcher", agent: "claude", permission_modes: ["default", "plan"] }],
  purposes: [
    {
      id: "assistant",
      name: "New Persona chats",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
    {
      id: "agent.new",
      name: "Coding Agents",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
  ],
};

interface MockOptions {
  policy?: PermissionPolicyProjection;
  migration?: PermissionMigrationView;
  onPut?: (body: Record<string, unknown>) => Response | Promise<Response> | undefined;
  putResponse?: (body: Record<string, unknown>, resolved: PermissionPolicyProjection) => Record<string, unknown>;
}

function installServer({
  policy = projectionOf("strict_control"),
  migration = explicitMigration,
  onPut,
  putResponse,
}: MockOptions = {}) {
  const writes: Record<string, unknown>[] = [];
  let current: Record<string, unknown> = {
    manager: "assistant",
    approval_mirror_main: true,
    approval_inline_preview: false,
    owner_reply_approval: false,
    persistent_owner_action_cards: false,
    owner_reply_approval_phrases: ["approve"],
    permission_tier: "default",
    permission_tier_explicit: true,
    default_permission_mode: "default",
    orchestration_policy: "guided",
    auto_approve_reversible_settings: true,
    permission_policy: policy,
    permission_migration: migration,
  };
  vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
    const path = String(input).split("?")[0];
    const method = (init?.method ?? "GET").toUpperCase();
    if (path.endsWith("/assistant") && method === "PUT") {
      const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
      writes.push(body);
      const override = await onPut?.(body);
      if (override) return override;
      const next = resolvePolicy(body.permission_policy);
      const workspaceTier = next.workspace.tier;
      const nextProfile = {
        ...current,
        permission_policy: next,
        permission_migration: explicitMigration,
        permission_tier: workspaceTier === "full_access" ? "bypassPermissions" : workspaceTier === "auto_edit" ? "acceptEdits" : "default",
        permission_tier_explicit: true,
        default_permission_mode: workspaceTier === "full_access" ? "bypassPermissions" : "default",
        orchestration_policy: workspaceTier === "full_access" ? "autonomous" : "guided",
        auto_approve_reversible_settings: workspaceTier !== "full_access",
        ...(putResponse ? putResponse(body, next) : {}),
      };
      current = nextProfile;
      return json(current);
    }
    if (path.endsWith("/assistant")) return json(current);
    if (path.endsWith("/model-config")) return json(modelConfig);
    if (path.endsWith("/assistant/outbound-messages")) return json({ identity: "bot", privacy: "rules_and_model" });
    if (path.endsWith("/assistant/standing-authorizations")) return json({ revision: 1, authorizations: [] });
    if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Persona" }] });
    return json({});
  }));
  return { writes, get current() { return current; } };
}

async function renderPermissions() {
  history.replaceState(null, "", "/settings?tab=safety");
  await act(async () => root.render(<PermissionsPage manager="assistant" />));
  await act(async () => vi.dynamicImportSettled());
  await flush();
}

const home = () => host.querySelector<HTMLElement>('[data-testid="permissions-policy-home"]')!;
const presetRadio = (preset: PermissionPreset) =>
  home().querySelector<HTMLInputElement>(`[data-testid="permission-preset-${preset}"] input[type="radio"]`)!;
const saveButton = () => home().querySelector<HTMLButtonElement>('[data-testid="permission-save"]')!;
const discardButton = () => home().querySelector<HTMLButtonElement>('[data-testid="permission-discard"]')!;
const selectValue = (testId: string) => home().querySelector<HTMLSelectElement>(`[data-testid="${testId}"]`)!;

async function chooseSelect(testId: string, value: string) {
  const select = selectValue(testId);
  await act(async () => {
    select.value = value;
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush(3);
}

async function click(element: HTMLElement | null) {
  expect(element).not.toBeNull();
  await act(async () => element!.click());
  await flush();
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  connectModuleHub(getState, subscribe);
  forgetModuleSwitches();
  resetModulesForTest();
  resetStore();
  writeSettingsScrollMode(false);
  resetManagerChoice();
  setRosterDefault("assistant");
  await initI18n("en");
  toastMock.calls.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  resetStore();
  resetModulesForTest();
  forgetModuleSwitches();
  localStorage.clear();
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("unified 3 + 1 Permissions home (#51621 Phase 2)", () => {
  it("renders the four blocks and three presets, prompts for broader authority, and syncs the derived store after save", async () => {
    const initial = projectionOf("strict_control");
    const server = installServer({ policy: initial });
    Object.assign(getState(), {
      loaded: true,
      assistant: {
        manager: "assistant",
        permission_policy: initial,
        permission_migration: explicitMigration,
        permission_tier: "default",
        default_permission_mode: "default",
        orchestration_policy: "guided",
        auto_approve_reversible_settings: true,
      },
    });
    await renderPermissions();

    expect(home()).not.toBeNull();
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    expect(home().getAttribute("data-permission-saved-preset")).toBe("strict_control");
    for (const heading of [
      "settings-agent-permissions.workspace_title",
      "settings-agent-permissions.personal_title",
      "settings-agent-permissions.credentials_title",
      "settings-agent-permissions.trigger_title",
      "settings-agent-permissions.boundaries_title",
    ]) {
      expect(host.textContent).toContain(t(heading));
    }
    for (const preset of ["strict_control", "developer_velocity", "full_custody"] as const) {
      expect(presetRadio(preset).checked).toBe(preset === "strict_control");
    }
    expect(home().querySelectorAll('[data-testid^="permission-workspace-tier-"]')).toHaveLength(3);
    expect(home().querySelectorAll('[data-testid^="permission-personal-"][data-testid$="-tier"]')).toHaveLength(3);
    expect(home().querySelectorAll('[data-testid^="permission-credential-"][data-testid$="-tier"]')).toHaveLength(4);
    expect(home().querySelectorAll('[data-testid^="permission-boundary-boundary_"]')).toHaveLength(5);
    expect(home().querySelector('[data-testid="permission-boundary-copy"]')!.textContent).toContain("does not copy permission tiers");
    expect(home().querySelector('[data-testid="permission-preset-saved-strict_control"]')).not.toBeNull();
    expect(saveButton().disabled).toBe(true);

    // Unsaved preset selection: draft is highlighted, saved marker stays on the saved server preset.
    await click(presetRadio("full_custody"));
    expect(home().getAttribute("data-permission-state")).toBe("unsaved");
    expect(home().getAttribute("data-permission-draft-preset")).toBe("full_custody");
    expect(home().getAttribute("data-permission-saved-preset")).toBe("strict_control");
    expect(home().querySelector('[data-testid="permission-preset-saved-strict_control"]')).not.toBeNull();
    expect(home().querySelector('[data-testid="permission-preset-saved-full_custody"]')).toBeNull();
    expect(home().querySelector('[data-testid="permission-preset-full_custody"]')!.getAttribute("data-preset-unsaved")).toBe("true");
    expect(server.writes).toEqual([]);

    // Saving broader authority opens the confirmation dialog without writing yet.
    await click(saveButton());
    expect(server.writes).toEqual([]);
    expect(document.body.querySelector("[data-permission-confirm-dialog]")).not.toBeNull();
    expect(document.body.textContent).toContain(t("settings-agent-permissions.confirm_boundary_copy"));
    await click(document.body.querySelector<HTMLButtonElement>('[data-testid="permission-confirm-save"]'));

    expect(server.writes).toEqual([{ permission_policy: { preset: "full_custody" }, confirm_autonomous: true }]);
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    expect(home().getAttribute("data-permission-saved-preset")).toBe("full_custody");
    expect(home().querySelector('[data-testid="permission-preset-saved-full_custody"]')).not.toBeNull();
    expect(toastMock.calls.some((call) => call.tone === "ok")).toBe(true);

    const assistant = getState().assistant as unknown as Record<string, unknown>;
    expect((assistant.permission_policy as PermissionPolicyProjection).preset).toBe("full_custody");
    expect((assistant.permission_migration as PermissionMigrationView).source).toBe("explicit_policy");
    expect(assistant.permission_tier).toBe("bypassPermissions");
    expect(assistant.permission_tier_explicit).toBe(true);
    expect(assistant.default_permission_mode).toBe("bypassPermissions");
    expect(assistant.orchestration_policy).toBe("autonomous");
    expect(assistant.auto_approve_reversible_settings).toBe(false);

    // Downgrading writes in one click with no confirmation dialog.
    await click(presetRadio("strict_control"));
    await click(saveButton());
    expect(document.body.querySelector("[data-permission-confirm-dialog]")).toBeNull();
    expect(server.writes.at(-1)).toEqual({ permission_policy: { preset: "strict_control" } });
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    expect(home().getAttribute("data-permission-saved-preset")).toBe("strict_control");
  });

  it("shows a plain-language legacy mixed migration banner and supports one-click reconfirm and downgrade", async () => {
    const mixedMigration: PermissionMigrationView = {
      source: "legacy_mixed",
      legacy_mixed: true,
      reconciliation_required: true,
      reasons: ["permission_tier maps to full_access but orchestration_policy is guided", "legacy workspace fields disagree; the stricter reading wins"],
      warnings: ["orchestration_policy autonomous conflicts with default_permission_mode; bypassPermissions is not migrated"],
    };
    const projected = { ...projectionOf("developer_velocity"), preset: "custom" as const };
    const server = installServer({ policy: projected, migration: mixedMigration });
    await renderPermissions();

    const banner = home().querySelector<HTMLElement>('[data-testid="permission-migration-banner"]')!;
    expect(banner).not.toBeNull();
    expect(banner.textContent).toContain(t("settings-agent-permissions.migration_title"));
    expect(banner.textContent).not.toMatch(/permission_tier|orchestration_policy|bypassPermissions|default_permission_mode|model_led|legacy_mixed/);
    expect(home().querySelector('[data-testid="permission-migration-reconfirm"]')!.textContent)
      .toBe(t("settings-agent-permissions.migration_reconfirm"));
    expect(home().querySelector('[data-testid="permission-migration-downgrade"]')!.textContent)
      .toBe(t("settings-agent-permissions.migration_downgrade"));

    // One click reconfirms the projected policy as a complete document.
    await click(home().querySelector<HTMLButtonElement>('[data-testid="permission-migration-reconfirm"]'));
    expect(server.writes).toHaveLength(1);
    const reconfirmPolicy = server.writes[0].permission_policy as Record<string, unknown>;
    expect(reconfirmPolicy.preset).toBeUndefined();
    expect(reconfirmPolicy.workspace).toEqual({ tier: "full_access", confirm_high_risk_changes: true });
    expect(reconfirmPolicy.personal).toBeDefined();
    expect(reconfirmPolicy.credentials).toBeDefined();
    expect(reconfirmPolicy.trigger).toBeDefined();
    expect(server.writes[0].confirm_autonomous).toBeUndefined();
    expect(home().querySelector('[data-testid="permission-migration-banner"]')).toBeNull();
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    expect(getState().assistant).toBeFalsy();

    // Legacy mixed state also supports a one-click downgrade to Strict control.
    const second = installServer({ policy: projected, migration: mixedMigration });
    await act(async () => root.unmount());
    root = createRoot(host);
    await renderPermissions();
    await click(home().querySelector<HTMLButtonElement>('[data-testid="permission-migration-downgrade"]'));
    expect(second.writes).toEqual([{ permission_policy: { preset: "strict_control" } }]);
    expect(home().querySelector('[data-testid="permission-migration-banner"]')).toBeNull();
    expect(home().getAttribute("data-permission-saved-preset")).toBe("strict_control");
  });

  it("distinguishes unsaved edits from saved selection, discards locally, and keeps saved state when the server does not confirm", async () => {
    const initial = projectionOf("developer_velocity");
    const server = installServer({ policy: initial });
    await renderPermissions();

    expect(home().getAttribute("data-permission-state")).toBe("saved");
    await chooseSelect("permission-personal-money_spending-tier", "full_delegation");
    expect(home().getAttribute("data-permission-state")).toBe("unsaved");
    expect(home().querySelector('[data-testid="permission-saved-summary"]')!.textContent)
      .toContain(t("settings-agent-permissions.preset_developer_velocity"));
    expect(home().querySelector('[data-testid="permission-draft-summary"]')!.textContent)
      .toContain(t("settings-agent-permissions.preset_custom"));
    expect(home().getAttribute("data-permission-saved-preset")).toBe("developer_velocity");
    expect(home().querySelector('[data-preset-saved="true"]')!.getAttribute("data-testid")).toBe("permission-preset-developer_velocity");
    expect(home().querySelector('[data-permission-block-unsaved="personal"]')).not.toBeNull();
    expect(server.writes).toEqual([]);

    await click(discardButton());
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    expect(selectValue("permission-personal-money_spending-tier").value).toBe("ask_every_time");
    expect(home().querySelector('[data-permission-block-unsaved="personal"]')).toBeNull();
    expect(server.writes).toEqual([]);

    // A downgrade-shaped block edit saves immediately; an unconfirmed response never paints the draft as saved.
    const invalid = installServer({
      policy: initial,
      onPut: () => json({ manager: "assistant", permission_migration: explicitMigration }),
    });
    await chooseSelect("permission-personal-money_spending-tier", "disabled");
    await click(saveButton());
    expect(invalid.writes).toHaveLength(1);
    expect(invalid.writes[0].confirm_autonomous).toBeUndefined();
    expect(document.body.querySelector("[data-permission-confirm-dialog]")).toBeNull();
    expect(home().querySelector('[data-testid="permission-save-error"]')!.textContent)
      .toContain(t("settings-agent-permissions.save_unconfirmed"));
    expect(home().getAttribute("data-permission-state")).toBe("unsaved");
    expect(home().getAttribute("data-permission-saved-preset")).toBe("developer_velocity");
    expect(home().querySelector('[data-testid="permission-preset-saved-developer_velocity"]')).not.toBeNull();
    expect(selectValue("permission-personal-money_spending-tier").value).toBe("disabled");
  });

  it("supports editing every block in a saved full policy document and preserves authority confirmation boundaries", async () => {
    const initial = projectionOf("strict_control");
    Object.assign(getState(), {
      loaded: true,
      assistant: { manager: "assistant", permission_policy: initial, permission_migration: explicitMigration },
    });
    const server = installServer({ policy: initial });
    await renderPermissions();

    await click(home().querySelector<HTMLInputElement>('[data-testid="permission-workspace-tier-auto_edit"] input[type="radio"]'));
    expect(home().querySelector('[data-testid="permission-confirm-high-risk"]')).toBeNull();
    await chooseSelect("permission-credential-passwords_login-tier", "full_delegation");
    await chooseSelect("permission-automation-tier", "full_delegation");
    expect(home().getAttribute("data-permission-state")).toBe("unsaved");
    expect(home().querySelector('[data-permission-block-unsaved="trigger"]')).not.toBeNull();

    await click(saveButton());
    expect(document.body.querySelector("[data-permission-confirm-dialog]")).not.toBeNull();
    await click(document.body.querySelector<HTMLButtonElement>('[data-testid="permission-confirm-save"]'));
    expect(server.writes).toHaveLength(1);
    expect(server.writes[0].confirm_autonomous).toBe(true);
    const body = server.writes[0].permission_policy as Record<string, unknown>;
    expect(body.preset).toBeUndefined();
    expect((body.workspace as Record<string, unknown>).tier).toBe("auto_edit");
    expect((body.workspace as Record<string, unknown>).confirm_high_risk_changes).toBe(true);
    expect((body.trigger as Record<string, unknown>).automation_tier).toBe("full_delegation");
    expect(home().getAttribute("data-permission-state")).toBe("saved");
    const assistant = getState().assistant as unknown as Record<string, unknown>;
    expect((assistant.permission_policy as PermissionPolicyProjection).trigger.automation_tier).toBe("full_delegation");
    expect(assistant.permission_tier).toBe("acceptEdits");
    expect(assistant.orchestration_policy).toBe("guided");
    expect(permissionPolicyEscalates(initial, server.current.permission_policy as PermissionPolicyProjection)).toBe(true);
  });

  it("keeps every new permission string in en, zh-Hans, and ja with matching keys and placeholders", () => {
    const languages = ["en", "zh-Hans", "ja"] as const;
    const placeholders = (text: string) => [...new Set([...text.matchAll(/\{(\w+)\}/g)].map((match) => match[1]))].sort();
    const permissionKeys = [
      "home_title", "home_intro", "presets_title", "presets_hint",
      "preset_strict_control", "preset_strict_control_desc", "preset_developer_velocity", "preset_developer_velocity_desc",
      "preset_recommended", "preset_full_custody", "preset_full_custody_desc", "preset_custom",
      "saved_preset", "draft_preset", "saved", "unsaved", "unsaved_changes", "all_changes_saved",
      "save_changes", "discard_changes", "saving", "saved_toast", "save_unconfirmed", "read_only",
      "workspace_title", "workspace_hint", "workspace_ask_every_time", "workspace_ask_every_time_desc",
      "workspace_auto_edit", "workspace_auto_edit_desc", "workspace_full_access", "workspace_full_access_desc",
      "confirm_high_risk", "confirm_high_risk_hint",
      "personal_title", "personal_hint", "personal_money_spending", "personal_health_privacy", "personal_speaking_as_owner",
      "personal_money_hint", "personal_health_hint", "personal_owner_hint",
      "personal_tier_disabled", "personal_tier_disabled_desc", "personal_tier_ask_every_time", "personal_tier_ask_every_time_desc",
      "personal_tier_auto_within_scope", "personal_tier_auto_within_scope_desc", "personal_tier_full_delegation", "personal_tier_full_delegation_desc",
      "credentials_title", "credentials_hint", "credential_passwords_login", "credential_second_factor",
      "credential_device_physical_lock", "credential_policy_settings_mutation",
      "credential_hint_passwords", "credential_hint_second_factor", "credential_hint_device", "credential_hint_policy",
      "credential_tier_disabled", "credential_tier_disabled_desc", "credential_tier_owner_isolated_only", "credential_tier_owner_isolated_only_desc",
      "credential_tier_managed_vault_auto_fill", "credential_tier_managed_vault_auto_fill_desc",
      "credential_tier_full_delegation", "credential_tier_full_delegation_desc",
      "trigger_title", "trigger_hint", "trigger_owner_direct", "trigger_owner_direct_desc",
      "trigger_automation_rules", "trigger_automation_rules_hint", "trigger_external_input", "trigger_external_input_hint",
      "automation_tier_draft", "automation_tier_rule_allowlist", "automation_tier_full_delegation",
      "automation_tier_draft_desc", "automation_tier_rule_allowlist_desc", "automation_tier_full_delegation_desc",
      "external_tier_ignore", "external_tier_read_only_draft", "external_tier_allowlisted", "external_tier_full_delegation",
      "external_tier_ignore_desc", "external_tier_read_only_draft_desc", "external_tier_allowlisted_desc", "external_tier_full_delegation_desc",
      "boundaries_title", "boundary_read_only_promotion", "boundary_irreversible_plans", "boundary_passwords_login_2fa",
      "boundary_physical_locks", "boundary_privacy_space_outbound", "boundary_copy_settings",
      "migration_title", "migration_mixed_desc", "migration_legacy_desc", "migration_invalid_desc",
      "migration_reconfirm", "migration_downgrade", "summary_not_set",
      "confirm_title", "confirm_intro", "confirm_boundary_secrets", "confirm_boundary_copy", "confirm_action",
      "open_permissions_home",
    ];
    const permissionCatalogs = Object.fromEntries(languages.map((lang) => [
      lang,
      JSON.parse(readFileSync(`src/i18n/locales/${lang}/settings-agent-permissions.json`, "utf8")) as Record<string, string>,
    ])) as Record<(typeof languages)[number], Record<string, string>>;
    const v2Catalogs = Object.fromEntries(languages.map((lang) => [
      lang,
      JSON.parse(readFileSync(`src/i18n/locales/${lang}/settings-v2.json`, "utf8")) as Record<string, string>,
    ])) as Record<(typeof languages)[number], Record<string, string>>;
    for (const key of permissionKeys) {
      for (const lang of languages) {
        expect(permissionCatalogs[lang][key], `${lang}/settings-agent-permissions.${key}`).toBeTruthy();
        expect(placeholders(permissionCatalogs[lang][key]), `${lang}/settings-agent-permissions.${key}`)
          .toEqual(placeholders(permissionCatalogs["zh-Hans"][key]));
      }
    }
    for (const lang of languages) {
      expect(v2Catalogs[lang].copy_permission_boundary_note, `${lang}/settings-v2.copy_permission_boundary_note`).toBeTruthy();
      expect(v2Catalogs[lang].hint_safety, `${lang}/settings-v2.hint_safety`).toBeTruthy();
    }
    expect(permissionCatalogs.en.boundary_copy_settings).toContain("does not copy permission tiers");
  });
});
