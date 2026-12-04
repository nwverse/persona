// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { ModelProvider } from "../../lib/model-config";
import { ModelSwitchAllCard } from "./ModelSwitchAllCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const providers: ModelProvider[] = [
  { id: "launcher.claude", name: "Claude Code", kind: "launcher", model: "claude-sonnet-4-6" },
  { id: "launcher.codex", name: "Codex", kind: "launcher", agent: "codex", model: "gpt-5.4" },
  { id: "launcher.api", name: "OpenAI API", kind: "api", api: "responses", model: "gpt-4.1" },
];

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("ModelSwitchAllCard", () => {
  it("hides gracefully when an older hub returns 404 for /model-config/overrides", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => json({ error: "not found" }, 404));

    await act(async () => {
      root.render(<ModelSwitchAllCard providers={providers} onChanged={vi.fn()} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="model-switch-all-card"]')).toBeNull();
  });

  it("previews changes, skipped incompatible items, and applies with rollback hint", async () => {
    const calls: { url: string; method: string; body?: Record<string, unknown> }[] = [];
    const onChanged = vi.fn();
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      calls.push({ url, method, body });

      if (url.includes("/model-config/overrides")) {
        return json({
          conversation_picks: [
            { session_id: "s1", title: "Release review", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-opus-4-6" } },
          ],
          routine_overrides: [
            { task_id: "rt1", title: "Morning brief", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-opus-4-6" } },
          ],
        });
      }
      if (url.includes("/providers/") && url.includes("/models")) {
        return json({ models: [{ id: "gpt-5.4", name: "GPT-5.4" }] });
      }
      if (url.includes("/model-config/switch-all")) {
        const dryRun = Boolean(body?.dry_run);
        return json({
          dry_run: dryRun,
          applied: !dryRun,
          target: { provider: "launcher.codex", provider_name: "Codex", model: "gpt-5.4", effort: "high" },
          active_profile_id: "work",
          active_profile_name: "Work",
          purposes: [
            {
              purpose_id: "assistant",
              name: "Conversation defaults",
              before: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-sonnet-4-6" },
              after: { provider: "launcher.codex", provider_name: "Codex", model: "gpt-5.4", effort: "high" },
            },
          ],
          tiers: [
            {
              tier: "core",
              before: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-sonnet-4-6" },
              after: { provider: "launcher.codex", provider_name: "Codex", model: "gpt-5.4", effort: "high" },
            },
          ],
          skipped: [
            {
              purpose_id: "meeting.room",
              name: "In-meeting conversation",
              sub_purpose: true,
              code: "incompatible",
              reason: "Runs only on Claude Code.",
            },
          ],
          conversation_picks: body?.clear_conversation_picks
            ? [{ session_id: "s1", title: "Release review", current: { provider: "launcher.claude", model: "claude-opus-4-6" } }]
            : [],
          routine_overrides: [],
          rollback_available: true,
          rollback_id: dryRun ? "" : "rb-9",
        });
      }
      return json({ error: "not found" }, 404);
    });

    await act(async () => {
      root.render(<ModelSwitchAllCard providers={providers} activeProfileName="Work" onChanged={onChanged} />);
    });
    await flush();

    const card = host.querySelector('[data-testid="model-switch-all-card"]');
    expect(card).not.toBeNull();
    expect(host.querySelector('[data-testid="reset-overrides-btn"]')?.textContent).toContain("2");

    // Pick Codex + high effort + check clear conversation picks
    const providerSel = host.querySelector('[data-testid="switch-all-provider"]') as HTMLSelectElement;
    const effortSel = host.querySelector('[data-testid="switch-all-effort"]') as HTMLSelectElement;
    const clearPicksBox = host.querySelector('[data-testid="switch-all-opt-picks"]') as HTMLInputElement;
    await act(async () => {
      providerSel.value = "launcher.codex";
      providerSel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    await act(async () => {
      effortSel.value = "high";
      effortSel.dispatchEvent(new Event("change", { bubbles: true }));
      clearPicksBox.click();
    });

    // Click preview
    const previewBtn = host.querySelector('[data-testid="switch-all-preview-btn"]') as HTMLButtonElement;
    await act(async () => {
      previewBtn.click();
    });
    await flush();

    expect(document.body.querySelector('[data-testid="switch-all-preview-purposes"]')?.textContent).toContain("Conversation defaults");
    expect(document.body.querySelector('[data-testid="switch-all-preview-tiers"]')?.textContent).toContain("core");
    expect(document.body.querySelector('[data-testid="switch-all-preview-skipped"]')?.textContent).toContain("Runs only on Claude Code.");
    expect(document.body.querySelector('[data-testid="switch-all-preview-picks"]')?.textContent).toContain("Release review");

    // Confirm apply
    const confirmBtn = document.body.querySelector('[data-testid="switch-all-confirm-btn"]') as HTMLButtonElement;
    await act(async () => {
      confirmBtn.click();
    });
    await flush();

    const applyCall = calls.find((c) => c.url.includes("/model-config/switch-all") && c.body?.dry_run === false);
    expect(applyCall).toBeDefined();
    expect(applyCall?.body?.provider).toBe("launcher.codex");
    expect(applyCall?.body?.clear_conversation_picks).toBe(true);
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it("opens standalone reset overrides dialog and confirms reset", async () => {
    const calls: { url: string; body?: Record<string, unknown> }[] = [];
    const onChanged = vi.fn();
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      calls.push({ url, body });
      if (url.includes("/model-config/overrides")) {
        return json({
          conversation_picks: [{ session_id: "s1", title: "Alpha chat", current: { provider_name: "Codex", model: "gpt-5.4" } }],
          routine_overrides: [],
        });
      }
      if (url.includes("/model-config/reset-overrides")) {
        const dryRun = Boolean(body?.dry_run);
        return json({
          dry_run: dryRun,
          applied: !dryRun,
          conversation_picks: [{ session_id: "s1", title: "Alpha chat", current: { provider_name: "Codex", model: "gpt-5.4" } }],
          routine_overrides: [],
        });
      }
      return json({ models: [] });
    });

    await act(async () => {
      root.render(<ModelSwitchAllCard providers={providers} onChanged={onChanged} />);
    });
    await flush();

    const resetBtn = host.querySelector('[data-testid="reset-overrides-btn"]') as HTMLButtonElement;
    await act(async () => {
      resetBtn.click();
    });
    await flush();

    expect(document.body.textContent).toContain("Alpha chat");
    const confirmReset = document.body.querySelector('[data-testid="reset-overrides-confirm-btn"]') as HTMLButtonElement;
    await act(async () => {
      confirmReset.click();
    });
    await flush();

    const resetApply = calls.find((c) => c.url.includes("/model-config/reset-overrides") && c.body?.dry_run === false);
    expect(resetApply).toBeDefined();
    expect(resetApply?.body?.clear_conversation_picks).toBe(true);
    expect(onChanged).toHaveBeenCalledTimes(1);
  });
});
