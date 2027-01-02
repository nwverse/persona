// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

const placementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  usageAccounts: [] as UsageAccount[],
  launcherQuotaAnswer: null as LauncherQuotaAnswer | null,
  gatewayQuotas: [] as { launchers: { name: string; display_name?: string }[]; checked_at: string; quota?: LauncherQuotaAnswer["quota"]; error?: string }[],
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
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

vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
  publicPlacementsSnapshot: () => placementsState.value,
}));

vi.mock("../lib/usage-windows", async (original) => ({
  ...(await original<typeof import("../lib/usage-windows")>()),
  useUsageWindows: () => placementsState.usageAccounts,
}));

vi.mock("../lib/usage-history", async (original) => ({
  ...(await original<typeof import("../lib/usage-history")>()),
  fetchUsageDays: () => Promise.resolve({ days: [] }),
  fetchUsageHours: () => Promise.reject(new Error("unused in test")),
}));

vi.mock("../lib/api", async (original) => {
  const real = await original<typeof import("../lib/api")>();
  return {
    ...real,
    api: (path: string, opts?: Parameters<typeof real.api>[1]) => {
      if (path.startsWith("/machines/live-rate")) {
        return Promise.reject(new real.ApiError(404, "not found", {}));
      }
      if (path.startsWith("/launchers/quotas")) {
        return Promise.resolve({ gateways: placementsState.gatewayQuotas });
      }
      if (path.startsWith("/launchers/") && path.includes("/quota")) {
        return Promise.resolve(placementsState.launcherQuotaAnswer ?? { unsupported: true });
      }
      return real.api(path, opts);
    },
  };
});

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: { features: string[]; machines: { id: string; name: string; online: boolean }[] }) => T): T =>
      select({ features: [], machines: [{ id: "m1", name: "Studio Mac", online: true }] }),
  };
});

import { initI18n } from "../i18n";
import { localSubscriptionQuota } from "../lib/panel-quotas";
import type { LauncherQuotaAnswer } from "../lib/quota";
import { setUsageAccountsHidden, USAGE_HIDE_ACCOUNTS_KEY } from "../lib/usage-account-mask";
import { togglePinnedUsageAccount, usageWindowPinId, type UsageAccount } from "../lib/usage-windows";
import { LauncherColumn } from "../ui/model-panel/Columns";
import { LauncherRow } from "../ui/model-panel/LauncherRow";
import { ComposerQuotaRing } from "./chat/ComposerQuotaRing";
import { QuotaLine } from "./chat/UltracodeControls";
import { GatewayQuotas } from "./machines/GatewayQuotas";
import { ResourcesSummary } from "./machines/ResourcesSummary";
import { Tokens as OverviewTokens } from "./overview/MorningSystem";
import { LauncherQuota } from "./settings/LauncherQuota";
import { UsageBars } from "./UsageBars";
import { UsagePanel, UsagePopover } from "./UsagePopover";
import {
  USAGE_HIDE_ACCOUNTS,
  USAGE_PINNED_BAR,
  USAGE_POPOVER_REGION,
  USAGE_REFRESH,
  USAGE_RESET_TIMELINE,
  USAGE_SCALE_TOGGLE,
  USAGE_UNCONNECTED,
  USAGE_VIEW_TOGGLE,
} from "./usage-popover-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = Date.UTC(2026, 11, 11, 12, 0, 0);
const EMAIL_ALICE = "alice@example.com";
const EMAIL_BOB = "bob.work@example.org";
const EMAIL_CHARLIE = "charlie@example.net";
const EMAIL_DANA = "dana@example.io";

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

function makeLegacySixEntrySnapshot(overrides: UIPlacementBucket[] = []): PublicPlacements {
  const legacyBucket: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
    entries: [
      webEntry(USAGE_REFRESH, "pinned"),
      webEntry(USAGE_SCALE_TOGGLE, "pinned"),
      webEntry(USAGE_VIEW_TOGGLE, "pinned"),
      webEntry(USAGE_PINNED_BAR, "pinned"),
      webEntry(USAGE_RESET_TIMELINE, "pinned"),
      webEntry(USAGE_UNCONNECTED, "pinned"),
    ],
  };
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-legacy"),
      baseline: [legacyBucket],
      overrides,
    },
    recommendation: {
      digest: "digest-legacy",
      baseline: [
        {
          ...legacyBucket,
          entries: [
            webEntry(USAGE_REFRESH, "pinned"),
            webEntry(USAGE_HIDE_ACCOUNTS, "pinned"),
            webEntry(USAGE_VIEW_TOGGLE, "pinned"),
            webEntry(USAGE_SCALE_TOGGLE, "pinned"),
            webEntry(USAGE_PINNED_BAR, "pinned"),
            webEntry(USAGE_RESET_TIMELINE, "pinned"),
            webEntry(USAGE_UNCONNECTED, "pinned"),
          ],
        },
      ],
    },
  };
}

function makeAllSevenSnapshot(overrides: UIPlacementBucket[] = []): PublicPlacements {
  const fullBucket: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
    entries: [
      webEntry(USAGE_REFRESH, "pinned"),
      webEntry(USAGE_HIDE_ACCOUNTS, "hidden"),
      webEntry(USAGE_VIEW_TOGGLE, "pinned"),
      webEntry(USAGE_SCALE_TOGGLE, "pinned"),
      webEntry(USAGE_PINNED_BAR, "pinned"),
      webEntry(USAGE_RESET_TIMELINE, "pinned"),
      webEntry(USAGE_UNCONNECTED, "pinned"),
    ],
  };
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-7"),
      baseline: [fullBucket],
      overrides,
    },
    recommendation: {
      digest: "digest-7",
      baseline: [fullBucket],
    },
  };
}

const sampleAccounts: UsageAccount[] = [
  {
    id: `claude:${EMAIL_ALICE}`,
    provider: "claude",
    name: "Claude Max 2",
    account_label: EMAIL_ALICE,
    plan: "Max",
    local: true,
    machines: ["Studio Mac"],
    sampled_at: new Date(NOW - 60_000).toISOString(),
    windows: [
      { label: "5h", window_minutes: 300, used_percent: 30, resets_at: new Date(NOW + 2 * 3600_000).toISOString() },
      { label: "7d", window_minutes: 10080, used_percent: 45, resets_at: new Date(NOW + 3 * 86400_000).toISOString() },
    ],
  },
  {
    id: "codex-email-title",
    provider: "codex",
    name: EMAIL_BOB,
    account_label: EMAIL_BOB,
    plan: "Pro",
    sources: ["Team Gateway"],
    sampled_at: new Date(NOW - 120_000).toISOString(),
    windows: [
      { label: "5h", window_minutes: 300, used_percent: 20, resets_at: new Date(NOW + 3 * 3600_000).toISOString() },
    ],
  },
  {
    id: "agy-embedded-alias",
    provider: "antigravity",
    name: `Work (${EMAIL_CHARLIE})`,
    account_label: "Team",
    plan: "Ultra",
    local: true,
    machines: ["Notebook"],
    sampled_at: new Date(NOW - 180_000).toISOString(),
    windows: [
      { label: "5h", window_minutes: 300, used_percent: 55, resets_at: new Date(NOW + 3600_000).toISOString() },
    ],
  },
];

function assertNoEmailsInDom(rootEl: Element | Document, emails: readonly string[]) {
  const html = (rootEl instanceof Document ? rootEl.body.innerHTML : rootEl.innerHTML).toLowerCase();
  const text = (rootEl instanceof Document ? (rootEl.body.textContent ?? "") : (rootEl.textContent ?? "")).toLowerCase();
  for (const email of emails) {
    const lower = email.toLowerCase();
    const domain = lower.split("@")[1]!;
    expect(html, `HTML leaked ${email}`).not.toContain(lower);
    expect(html, `HTML leaked domain ${domain}`).not.toContain(domain);
    expect(text, `text leaked ${email}`).not.toContain(lower);
    expect(text, `text leaked domain ${domain}`).not.toContain(domain);
  }
}

describe("usage account email masking across all quota surfaces", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    placementsState.value = undefined;
    placementsState.usageAccounts = [];
    await initI18n("en");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    localStorage.clear();
    placementsState.value = undefined;
    placementsState.usageAccounts = [];
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("toggles masking in UsagePopover cards, table, timeline, and persists across remounts without leaking emails into DOM or attributes", () => {
    placementsState.value = makeAllSevenSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
        entries: [{ id: uIPlacementID(USAGE_HIDE_ACCOUNTS), visibility: "pinned" }],
      },
    ]);
    act(() => {
      root.render(
        <UsagePopover
          open
          accounts={sampleAccounts}
          now={NOW}
          refreshable
          defaultViewMode="cards"
          defaultTimelineOpen
        />,
      );
    });

    const toggle = () => host.querySelector<HTMLButtonElement>(`[data-usage-hide-accounts] button`)!;
    expect(toggle()).not.toBeNull();
    expect(toggle().getAttribute("aria-pressed")).toBe("false");
    expect(toggle().getAttribute("aria-label")).toBe("Hide accounts");
    // Unmasked by default
    expect(host.textContent).toContain(EMAIL_ALICE);
    expect(host.textContent).toContain(EMAIL_BOB);
    expect(host.textContent).toContain(EMAIL_CHARLIE);

    // Click toggle -> masked in cards + timeline
    act(() => toggle().click());
    expect(localStorage.getItem(USAGE_HIDE_ACCOUNTS_KEY)).toBe("1");
    expect(toggle().getAttribute("aria-pressed")).toBe("true");
    expect(toggle().getAttribute("aria-label")).toBe("Show accounts");

    // Non-email aliases, plans, sources, non-email account_label stay visible
    expect(host.textContent).toContain("Claude Max 2");
    expect(host.textContent).toContain("Studio Mac");
    expect(host.textContent).toContain("Team Gateway");
    expect(host.textContent).toContain("Team");
    expect(host.textContent).toContain("Work (");
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);

    // Entire DOM (text + attributes) contains zero raw emails or domains
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);

    // Switch to table view -> still masked, zero leaks in table cells/attributes/tooltips
    act(() => {
      root.render(
        <UsagePopover
          key="table-remount"
          open
          accounts={sampleAccounts}
          now={NOW}
          refreshable
          defaultViewMode="table"
          defaultTimelineOpen
        />,
      );
    });
    expect(toggle().getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector("[data-usage-table]")).not.toBeNull();
    expect(host.querySelectorAll("[data-usage-table] [data-usage-mosaic]").length).toBeGreaterThan(0);
    expect(host.textContent).toContain("Claude Max 2");
    expect(host.textContent).toContain("Studio Mac");
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);
  });

  it("keeps the alias edit input unchanged when the user explicitly clicks Edit", () => {
    setUsageAccountsHidden(true);
    act(() => {
      root.render(
        <UsagePopover
          open
          accounts={[sampleAccounts[1]]}
          now={NOW}
          defaultViewMode="cards"
        />,
      );
    });
    // Before clicking edit, email is absent from DOM
    assertNoEmailsInDom(host, [EMAIL_BOB]);

    // Edit button's aria-label uses readable "Account hidden" instead of raw email
    const editBtn = host.querySelector<HTMLButtonElement>("[data-usage-alias] button")!;
    expect(editBtn.getAttribute("aria-label")).toBe("Edit alias for Account hidden");

    // Clicking Edit reveals the real placeholder inside the edit input
    act(() => editBtn.click());
    const input = host.querySelector<HTMLInputElement>("input")!;
    expect(input).not.toBeNull();
    expect(input.placeholder).toBe(EMAIL_BOB);
  });

  it("keeps the button hidden by default on fresh and pre-upgrade saved layouts, shows it after opting in, and keeps accounts masked if later hidden", () => {
    // 1. Fresh/default layout (placements undefined) hides the button by default.
    placementsState.value = undefined;
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    expect(host.querySelector("[data-usage-hide-accounts]")).toBeNull();
    expect(
      [...host.querySelectorAll<HTMLElement>("[data-usage-header-actions] > [data-ui-placement]")].map(
        (el) => el.dataset.uiPlacement,
      ),
    ).toEqual([USAGE_REFRESH, USAGE_SCALE_TOGGLE, USAGE_VIEW_TOGGLE]);

    // 2. Pre-upgrade saved layout (legacy 6 entries) also does NOT auto-show the button.
    placementsState.value = makeLegacySixEntrySnapshot();
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    expect(host.querySelector("[data-usage-hide-accounts]")).toBeNull();
    expect(
      [...host.querySelectorAll<HTMLElement>("[data-usage-header-actions] > [data-ui-placement]")].map(
        (el) => el.dataset.uiPlacement,
      ),
    ).toEqual([USAGE_REFRESH, USAGE_SCALE_TOGGLE, USAGE_VIEW_TOGGLE]);

    // 3. After the user enables core/usage.hide-accounts in Settings > Interface layout, it appears beside Refresh and stays across remount.
    placementsState.value = makeAllSevenSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
        entries: [{ id: uIPlacementID(USAGE_HIDE_ACCOUNTS), visibility: "pinned" }],
      },
    ]);
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    const headerIds = [
      ...host.querySelectorAll<HTMLElement>("[data-usage-header-actions] > [data-ui-placement]"),
    ].map((el) => el.dataset.uiPlacement);
    expect(headerIds).toEqual([USAGE_REFRESH, USAGE_HIDE_ACCOUNTS, USAGE_VIEW_TOGGLE, USAGE_SCALE_TOGGLE]);

    // Turn masking on
    act(() => host.querySelector<HTMLButtonElement>("[data-usage-hide-accounts] button")!.click());
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);

    // Remounting preserves both the opted-in button and the enabled masking state
    act(() => root.unmount());
    root = createRoot(host);
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    expect(host.querySelector("[data-usage-hide-accounts]")).not.toBeNull();
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);

    // 4. User later hides core/usage.hide-accounts in Interface Layout -> button disappears, masking stays ON!
    placementsState.value = makeAllSevenSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
        entries: [{ id: uIPlacementID(USAGE_HIDE_ACCOUNTS), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    expect(host.querySelector("[data-usage-hide-accounts]")).toBeNull();
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);
  });

  it("supports the toggle in UsagePanel as well when opted in", () => {
    placementsState.value = makeAllSevenSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(USAGE_POPOVER_REGION),
        entries: [{ id: uIPlacementID(USAGE_HIDE_ACCOUNTS), visibility: "pinned" }],
      },
    ]);
    act(() => {
      root.render(<UsagePanel onClose={() => {}} accounts={sampleAccounts} now={NOW} refreshable defaultViewMode="table" />);
    });
    const btn = host.querySelector<HTMLButtonElement>("[data-usage-hide-accounts] button")!;
    expect(btn).not.toBeNull();
    act(() => btn.click());
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);
  });

  it("masks emails across UsageBars summary, compact, icon, and dense collision tags synchronously", () => {
    const emailAccounts: UsageAccount[] = [
      {
        id: `codex:${EMAIL_ALICE}`,
        provider: "codex",
        name: EMAIL_ALICE,
        account_label: EMAIL_ALICE,
        sampled_at: new Date(NOW - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 85 }],
      },
      {
        id: `codex:${EMAIL_BOB}`,
        provider: "codex",
        name: EMAIL_BOB,
        account_label: EMAIL_BOB,
        sampled_at: new Date(NOW - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 88 }],
      },
      {
        id: `codex:${EMAIL_CHARLIE}`,
        provider: "codex",
        name: EMAIL_CHARLIE,
        account_label: EMAIL_CHARLIE,
        sampled_at: new Date(NOW - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 90 }],
      },
    ];

    act(() => {
      root.render(
        <div>
          <UsageBars accounts={[emailAccounts[0]]} now={NOW} />
          <UsageBars accounts={emailAccounts} now={NOW} />
          <UsageBars accounts={[emailAccounts[0]]} now={NOW} variant="compact" />
          <UsageBars accounts={[emailAccounts[0]]} now={NOW} variant="icon" />
        </div>,
      );
    });
    expect(host.innerHTML).toContain(EMAIL_ALICE);

    // Flipping the shared toggle updates UsageBars immediately via storage event
    act(() => setUsageAccountsHidden(true));
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    // Tooltips and aria labels use readable "Account hidden"
    expect(host.innerHTML).toContain("Account hidden");
  });

  it("masks emails in ComposerQuotaRing chip aria-label and portal popover", () => {
    const freshNow = Date.now();
    placementsState.usageAccounts = [
      {
        id: "claude-ring",
        provider: "claude",
        name: EMAIL_ALICE,
        account_label: EMAIL_ALICE,
        local: true,
        machines: ["Studio Mac"],
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 30, resets_at: new Date(freshNow + 3600_000).toISOString() }],
      },
    ];
    act(() => {
      root.render(
        <ComposerQuotaRing
          machineId="m1"
          selection={{ engine: "claude", provider: "claude" }}
          assistant={{ info: { launchers: [], unavailable: [] } }}
        />,
      );
    });
    const trigger = host.querySelector<HTMLButtonElement>("button")!;
    expect(trigger).not.toBeNull();
    act(() => trigger.click());
    expect(document.body.innerHTML).toContain(EMAIL_ALICE);

    act(() => setUsageAccountsHidden(true));
    expect(trigger.getAttribute("aria-label")).toContain("Account hidden");
    expect(document.body.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    assertNoEmailsInDom(document, [EMAIL_ALICE]);
  });

  it("masks emails in ResourcesSummary QuotaCard for both single and multiple accounts", () => {
    const freshNow = Date.now();
    placementsState.usageAccounts = [
      {
        id: `agy:${EMAIL_DANA}`,
        provider: "agy",
        name: EMAIL_DANA,
        account_label: EMAIL_DANA,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 25 }],
      },
      {
        id: `codex:${EMAIL_ALICE}`,
        provider: "codex",
        name: "Codex Main",
        account_label: EMAIL_ALICE,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "7d", window_minutes: 10080, used_percent: 40 }],
      },
      {
        id: `codex:${EMAIL_BOB}`,
        provider: "codex",
        name: EMAIL_BOB,
        account_label: EMAIL_BOB,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "7d", window_minutes: 10080, used_percent: 50 }],
      },
    ];
    act(() => {
      root.render(<ResourcesSummary machines={[]} onSection={() => {}} onMachine={() => {}} />);
    });
    expect(host.innerHTML).toContain(EMAIL_DANA);
    expect(host.innerHTML).toContain(EMAIL_ALICE);

    act(() => setUsageAccountsHidden(true));
    expect(host.textContent).toContain("Codex Main");
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    assertNoEmailsInDom(host, [EMAIL_DANA, EMAIL_ALICE, EMAIL_BOB]);
  });

  it("masks email account names in UltracodeControls QuotaLine", () => {
    act(() => {
      root.render(
        <QuotaLine
          quota={{
            name: EMAIL_ALICE,
            windows: [{ kind: "5h", percent: 42 }],
            warn: false,
            stale: false,
            sampled_at: new Date(NOW - 30_000).toISOString(),
          }}
          warn={false}
          now={NOW}
        />,
      );
    });
    expect(host.textContent).toContain(EMAIL_ALICE);

    act(() => setUsageAccountsHidden(true));
    expect(host.textContent).toContain("Account hidden");
    assertNoEmailsInDom(host, [EMAIL_ALICE]);
  });

  it("masks emails inside external account notice and headline across UsageBars, UsagePopover, and ResourcesSummary", () => {
    const freshNow = Date.now();
    const noticeAccount: UsageAccount = {
      id: "notice-acct",
      provider: "claude",
      name: "Claude Team",
      headline: `Sign in again for ${EMAIL_ALICE}`,
      notice: `Session expired for ${EMAIL_BOB}`,
      sampled_at: new Date(freshNow - 30_000).toISOString(),
      windows: [],
    };
    const noticeWithWindow: UsageAccount = {
      ...noticeAccount,
      id: "notice-win-acct",
      windows: [{ label: "5h", window_minutes: 300, used_percent: 40, resets_at: new Date(freshNow + 3600_000).toISOString() }],
    };
    placementsState.usageAccounts = [noticeAccount];

    act(() => {
      root.render(
        <div>
          <UsageBars accounts={[noticeAccount]} now={freshNow} />
          <UsageBars accounts={[noticeAccount]} now={freshNow} variant="compact" />
          <UsageBars accounts={[noticeAccount]} now={freshNow} variant="icon" />
          <UsagePopover open accounts={[noticeAccount, noticeWithWindow]} now={freshNow} defaultViewMode="cards" />
          <UsagePopover open accounts={[noticeAccount, noticeWithWindow]} now={freshNow} defaultViewMode="table" />
          <ResourcesSummary machines={[]} onSection={() => {}} onMachine={() => {}} />
        </div>,
      );
    });
    expect(host.innerHTML).toContain(EMAIL_ALICE);
    expect(host.innerHTML).toContain(EMAIL_BOB);

    act(() => setUsageAccountsHidden(true));
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB]);
    // Verify title and aria-label on UsageBars notices and ResourcesSummary notes use readable "Account hidden"
    const noticeTitles = Array.from(host.querySelectorAll<HTMLElement>("[title], [aria-label]"))
      .map((el) => `${el.getAttribute("title") ?? ""} ${el.getAttribute("aria-label") ?? ""}`)
      .join("\n");
    expect(noticeTitles).toContain("Session expired for Account hidden");
    expect(noticeTitles).toContain("Sign in again for Account hidden");
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
  });

  it("masks email account names in Overview MorningSystem Tokens quota rows", async () => {
    const freshNow = Date.now();
    placementsState.usageAccounts = [
      {
        id: `codex:${EMAIL_ALICE}`,
        provider: "codex",
        name: EMAIL_ALICE,
        account_label: EMAIL_ALICE,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 35, resets_at: new Date(freshNow + 3600_000).toISOString() }],
      },
      {
        id: `claude:${EMAIL_BOB}`,
        provider: "claude",
        name: `Team ${EMAIL_BOB}`,
        account_label: EMAIL_BOB,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "7d", window_minutes: 10080, used_percent: 55 }],
      },
      {
        id: "claude:alias-only",
        provider: "claude",
        name: "Claude Max",
        account_label: EMAIL_CHARLIE,
        sampled_at: new Date(freshNow - 30_000).toISOString(),
        windows: [{ label: "7d", window_minutes: 10080, used_percent: 20 }],
      },
    ];

    await act(async () => {
      root.render(<OverviewTokens />);
    });
    expect(host.textContent).toContain(EMAIL_ALICE);
    expect(host.textContent).toContain(EMAIL_BOB);
    expect(host.textContent).toContain("Claude Max");

    await act(async () => setUsageAccountsHidden(true));
    expect(host.textContent).toContain("Claude Max");
    expect(host.textContent).toContain("Account hidden");
    expect(host.querySelectorAll("[data-usage-mosaic]").length).toBe(2);
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);
  });

  it("masks distinct emails across every extension/account free-text field on all quota surfaces and leaves them intact when masking is off", async () => {
    const freshNow = Date.now();
    const resets = new Date(freshNow + 3 * 3600_000).toISOString();
    const longResets = new Date(freshNow + 72 * 3600_000).toISOString();
    const E_NAME = "nameacct@example.com";
    const E_LABEL = "labelacct@example.com";
    const E_PLAN = "planacct@example.com";
    const E_HEADLINE = "headlineacct@example.com";
    const E_NOTICE = "noticeacct@example.com";
    const E_TITLE = "titlewin@example.com";
    const E_GROUP = "groupwin@example.com";
    const E_MODEL = "modelwin@example.com";
    const E_NOTE = "notewin@example.com";
    const E_MODEL_2 = "modeltwo@example.com";
    const E_KEY = "keyacct@example.com";
    const E_WEEKLY = "weeklywin@example.com";
    const E_ERROR = "erroracct@example.com";
    const ALL_EMAILS = [E_NAME, E_LABEL, E_PLAN, E_HEADLINE, E_NOTICE, E_TITLE, E_GROUP, E_MODEL, E_NOTE, E_MODEL_2, E_KEY, E_WEEKLY, E_ERROR];

    const fullAccount: UsageAccount = {
      id: `ext:${E_NAME}`,
      provider: "claude",
      name: E_NAME,
      account_label: E_LABEL,
      plan: `Team (${E_PLAN})`,
      headline: `Account summary for ${E_HEADLINE}`,
      notice: `Action required for ${E_NOTICE}`,
      local: true,
      machines: ["Studio Mac"],
      sampled_at: new Date(freshNow - 30_000).toISOString(),
      windows: [
        {
          label: "5h",
          window_minutes: 300,
          used_percent: 45,
          resets_at: resets,
          title: `Cap for ${E_TITLE}`,
          group: `Pool ${E_GROUP}`,
          model: `Claude ${E_MODEL}`,
          note: `Quota note for ${E_NOTE}`,
        },
        {
          label: "7d",
          window_minutes: 10080,
          used_percent: 62,
          resets_at: longResets,
          model: `Claude ${E_MODEL_2}`,
        },
      ],
    };
    const agyAccount: UsageAccount = {
      id: `agy:${E_NAME}`,
      provider: "antigravity",
      name: E_NAME,
      local: true,
      machines: ["Studio Mac"],
      sampled_at: new Date(freshNow - 30_000).toISOString(),
      windows: [
        { label: "7d", window_minutes: 10080, used_percent: 30, resets_at: longResets, model: `Gemini ${E_MODEL}` },
        { label: "7d", window_minutes: 10080, used_percent: 55, resets_at: longResets, model: `Claude ${E_MODEL_2}` },
      ],
    };

    const localQuota = localSubscriptionQuota([fullAccount], "claude", "Studio Mac");
    expect(localQuota?.quota?.gateway_name).toBe(E_NAME);
    const agyQuota = localSubscriptionQuota([agyAccount], "antigravity", "Studio Mac");
    expect(agyQuota?.quota?.gateway_name).toBe(E_NAME);
    expect(agyQuota?.quota?.pool_summaries?.length).toBe(2);

    placementsState.usageAccounts = [fullAccount];
    placementsState.launcherQuotaAnswer = {
      machine: "m1",
      checked_at: fullAccount.sampled_at,
      quota: {
        gateway: "claude",
        gateway_name: E_NAME,
        key_name: E_KEY,
        note: `Gateway note for ${E_NOTE}`,
        budget: localQuota?.quota?.budget,
        pools: [
          {
            name: `Pool ${E_GROUP}`,
            detail: `Detail for ${E_NOTICE}`,
            windows: [{ label: "5h", used_ratio: 0.45 }],
            models: [{ model: `Model ${E_MODEL}`, windows: [{ label: "5h", used_ratio: 0.45 }] }],
          },
        ],
      },
    };
    const weeklyLabelQuota: LauncherQuotaAnswer = {
      checked_at: fullAccount.sampled_at,
      quota: {
        gateway: "claude",
        gateway_name: E_NAME,
        budget: [{ label: `Weekly (${E_WEEKLY})`, used_ratio: 0.35 }],
      },
    };
    placementsState.gatewayQuotas = [
      {
        launchers: [{ name: "claude", display_name: "Claude Code" }],
        checked_at: fullAccount.sampled_at,
        quota: {
          gateway: "claude",
          gateway_name: E_NAME,
          key_name: E_LABEL,
          note: `Gateway note for ${E_NOTE}`,
          budget: localQuota?.quota?.budget,
        },
      },
      {
        launchers: [{ name: "codex", display_name: "Codex" }],
        checked_at: fullAccount.sampled_at,
        error: `Gateway rejected ${E_ERROR}`,
      },
    ];

    const pinWinId = usageWindowPinId(fullAccount.id, fullAccount.windows[0]);
    togglePinnedUsageAccount(pinWinId);

    const renderAll = async () => {
      await act(async () => {
        root.render(
          <div>
            <UsagePopover open accounts={[fullAccount]} now={freshNow} defaultViewMode="cards" />
            <UsagePopover open accounts={[fullAccount]} now={freshNow} defaultViewMode="table" />
            <UsageBars accounts={[fullAccount]} now={freshNow} />
            <UsageBars accounts={[fullAccount]} now={freshNow} variant="compact" />
            <UsageBars accounts={[fullAccount]} now={freshNow} variant="icon" />
            <ComposerQuotaRing
              machineId="m1"
              selection={{ engine: "claude", provider: "claude" }}
              assistant={{ info: { launchers: [], unavailable: [] } }}
            />
            <ResourcesSummary machines={[]} onSection={() => {}} onMachine={() => {}} />
            <OverviewTokens />
            <LauncherQuota name="claude" />
            <GatewayQuotas />
            <LauncherColumn
              providers={[
                { id: "antigravity-custom", name: "Antigravity", engine: "agy", models: [] },
                { id: "claude-custom", name: "Claude", engine: "claude", models: [] },
              ]}
              state={{ current: null, recommended: [] }}
              quotas={{
                ...(agyQuota ? { "antigravity-custom": agyQuota } : {}),
                "claude-custom": weeklyLabelQuota,
              }}
              side="antigravity-custom"
              saved={false}
              frozen={false}
              onSide={() => {}}
            />
            <LauncherRow
              provider={{ id: "claude-custom", name: "Claude", engine: "claude", models: [] }}
              state={{ current: null, recommended: [] }}
              quota={weeklyLabelQuota}
              expanded={false}
              frozen={false}
              onToggle={() => {}}
            />
            <QuotaLine
              quota={{
                name: E_NAME,
                windows: [{ kind: "5h", percent: 45 }],
                warn: false,
                stale: false,
                sampled_at: fullAccount.sampled_at,
              }}
              warn={false}
              now={freshNow}
            />
          </div>,
        );
      });
    };

    try {
      await renderAll();
      // Expand timeline sections, ComposerQuotaRing popover, QuotaReport by_model rows, and LauncherColumn pool summary hover
      await act(async () => {
        host.querySelectorAll<HTMLButtonElement>("[data-usage-timeline-toggle]").forEach((btn) => btn.click());
        host.querySelectorAll<HTMLButtonElement>('[data-testid="launcher-quota"] button[aria-expanded="false"]').forEach((btn) => btn.click());
        host.querySelector<HTMLButtonElement>('[data-ui-placement="core/composer.quota-ring"]')?.click();
        host.querySelector<HTMLButtonElement>('[data-panel-side="antigravity-custom"]')?.focus();
      });

      // Off: raw values appear normally across rendered surfaces
      const offHtml = document.body.innerHTML.toLowerCase();
      for (const email of ALL_EMAILS) {
        expect(offHtml, `expected ${email} to render when masking is off`).toContain(email.toLowerCase());
      }

      // On: zero raw emails anywhere in DOM or attributes, while underlying data helper preserves raw gateway_name
      await act(async () => setUsageAccountsHidden(true));
      expect(localSubscriptionQuota([fullAccount], "claude", "Studio Mac")?.quota?.gateway_name).toBe(E_NAME);
      assertNoEmailsInDom(document, ALL_EMAILS);
      expect(document.body.querySelectorAll("[data-usage-mosaic]").length).toBeGreaterThan(0);
    } finally {
      togglePinnedUsageAccount(pinWinId);
    }
  });
});
