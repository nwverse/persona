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
    api: (path: string, opts?: Parameters<typeof real.api>[1]) =>
      path.startsWith("/machines/live-rate")
        ? Promise.reject(new real.ApiError(404, "not found", {}))
        : real.api(path, opts),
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
import { setUsageAccountsHidden, USAGE_HIDE_ACCOUNTS_KEY } from "../lib/usage-account-mask";
import type { UsageAccount } from "../lib/usage-windows";
import { ComposerQuotaRing } from "./chat/ComposerQuotaRing";
import { QuotaLine } from "./chat/UltracodeControls";
import { ResourcesSummary } from "./machines/ResourcesSummary";
import { Tokens as OverviewTokens } from "./overview/MorningSystem";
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
      webEntry(USAGE_HIDE_ACCOUNTS, "pinned"),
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
  const html = rootEl instanceof Document ? rootEl.body.innerHTML : rootEl.innerHTML;
  const text = rootEl instanceof Document ? (rootEl.body.textContent ?? "") : (rootEl.textContent ?? "");
  for (const email of emails) {
    const domain = email.split("@")[1]!;
    expect(html).not.toContain(email);
    expect(html).not.toContain(domain);
    expect(text).not.toContain(email);
    expect(text).not.toContain(domain);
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

  it("shows the button automatically on pre-upgrade saved layouts and keeps accounts masked even if the button is later hidden", () => {
    // 1. Pre-upgrade saved layout (only legacy 6 entries) still renders the new button beside Refresh.
    placementsState.value = makeLegacySixEntrySnapshot();
    act(() => {
      root.render(<UsagePopover open accounts={sampleAccounts} now={NOW} refreshable />);
    });
    const headerIds = [
      ...host.querySelectorAll<HTMLElement>("[data-usage-header-actions] > [data-ui-placement]"),
    ].map((el) => el.dataset.uiPlacement);
    expect(headerIds).toEqual([USAGE_REFRESH, USAGE_HIDE_ACCOUNTS, USAGE_SCALE_TOGGLE, USAGE_VIEW_TOGGLE]);

    // Turn masking on
    act(() => host.querySelector<HTMLButtonElement>("[data-usage-hide-accounts] button")!.click());
    assertNoEmailsInDom(host, [EMAIL_ALICE, EMAIL_BOB, EMAIL_CHARLIE]);

    // 2. User later hides core/usage.hide-accounts in Interface Layout -> button disappears, masking stays ON!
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

  it("supports the toggle in UsagePanel as well", () => {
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
});
