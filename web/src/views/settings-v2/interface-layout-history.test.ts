// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { setPairedToken } from "../../lib/api";
import { clearFeedCache, feedCacheScope, scopedKey } from "../../lib/feed-cache";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementVariantID,
  type UIPlacementOwnerRef,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import type { PrivatePlacements, PublicPlacements } from "../../lib/ui-placements-client";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptPlacementID,
} from "../chat/composer-saved-prompt-placements";
import {
  buildPrivateRollbackOps,
  buildRollbackOps,
  canonicalizeLayoutPayload,
  captureLayoutHistoryPayload,
  createLayoutHistoryStore,
  fingerprintLayoutPayload,
  LAYOUT_HISTORY_COOLDOWN_MS,
  LAYOUT_HISTORY_MAX_ENTRIES,
  LAYOUT_HISTORY_STORAGE_PREFIX,
  layoutHistoryStore,
  summarizeLayoutPayload,
  type LayoutHistoryPayload,
} from "./interface-layout-history";
import { buildScopeResetPlan } from "./interface-layout-model";
import { WORKBENCH_REGIONS } from "./interface-layout-catalog";

function makeMemoryStorage(opts?: { throwOnGet?: boolean; maxBytes?: number; blockSet?: boolean }): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear() {
      map.clear();
    },
    getItem(key: string) {
      if (opts?.throwOnGet) throw new Error("SecurityError");
      return map.get(key) ?? null;
    },
    key(index: number) {
      return [...map.keys()][index] ?? null;
    },
    removeItem(key: string) {
      map.delete(key);
    },
    setItem(key: string, value: string) {
      if (opts?.blockSet) throw new DOMException("QuotaExceededError", "QuotaExceededError");
      if (opts?.maxBytes !== undefined && value.length > opts.maxBytes) {
        throw new DOMException("QuotaExceededError", "QuotaExceededError");
      }
      map.set(key, value);
    },
  };
}

function makePayload(tag: string, extra?: Partial<LayoutHistoryPayload>): LayoutHistoryPayload {
  return {
    publicOverrides: tag
      ? [
          {
            region_id: "core/conversation.header",
            entries: [{ id: `core/conversation.${tag}`, visibility: "hidden" }],
          },
        ]
      : [],
    ...extra,
  };
}

const PUBLIC_OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const PRIVATE_OWNER: UIPlacementOwnerRef = {
  kind: "assistant_private",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

function makePublicSnapshot(overrides: PublicPlacements["layout"]["overrides"] = []): PublicPlacements {
  const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
    id: uIPlacementID(id),
    visibility,
    binding: { hosts: ["web"] as ("web")[] },
  });
  return {
    layout: {
      owner: PUBLIC_OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          limit: 4,
          variant: uIPlacementVariantID("default"),
          entries: [
            webEntry("core/conversation.tasks", "pinned"),
            webEntry("core/conversation.files", "pinned"),
          ],
        },
        {
          region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
          scope: uIPlacementScope("global"),
          entries: [webEntry("core/navigation.search-chats", "pinned")],
        },
      ],
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          limit: 4,
          variant: uIPlacementVariantID("default"),
          entries: [
            webEntry("core/conversation.tasks", "pinned"),
            webEntry("core/conversation.files", "pinned"),
            webEntry("core/conversation.share", "more"),
          ],
        },
        {
          region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
          scope: uIPlacementScope("global"),
          entries: [webEntry("core/navigation.search-chats", "pinned")],
        },
      ],
      variant_choices: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          variants: [uIPlacementVariantID("compact")],
        },
      ],
    },
  };
}

function makePrivateSnapshot(overrides: PrivatePlacements["layout"]["overrides"] = []): PrivatePlacements {
  const p1 = savedPromptPlacementID("prompt-a");
  const p2 = savedPromptPlacementID("prompt-b");
  return {
    layout: {
      owner: PRIVATE_OWNER,
      revision: uIPlacementRevision("priv-rev-1"),
      baseline: [
        {
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [
            { id: p1, visibility: "more", binding: { hosts: ["web"] } },
            { id: p2, visibility: "more", binding: { hosts: ["web"] } },
          ],
        },
      ],
      overrides,
    },
    recommendation: {
      digest: "priv-digest-1",
      baseline: [
        {
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [
            { id: p1, visibility: "more", binding: { hosts: ["web"] } },
            { id: p2, visibility: "more", binding: { hosts: ["web"] } },
          ],
        },
      ],
    },
  };
}

describe("interface-layout-history store & anti-churn coalescing", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("coalesces rapid consecutive edits within the 10-minute window into pre-edit baseline + single settled snapshot", () => {
    vi.useFakeTimers();
    let clock = 1_700_000_000_000;
    const storage = makeMemoryStorage();
    const store = createLayoutHistoryStore({ storage, now: () => clock });
    const scope = "web:regular";

    const s0 = makePayload("");
    const s1 = makePayload("tasks");
    const s2 = makePayload("files");
    const s3 = {
      publicOverrides: [
        {
          region_id: "core/conversation.header",
          entries: [
            { id: "core/conversation.tasks", visibility: "hidden" as const },
            { id: "core/conversation.files", visibility: "more" as const },
          ],
        },
      ],
    };

    // Edit 1 at t=0: captures pre-edit baseline s0 once.
    const r1 = store.recordEdit(scope, s0, s1);
    expect(r1.capturedBaseline).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(1);
    expect(store.getEntries(scope)[0]?.reason).toBe("pre_edit");
    expect(store.getEntries(scope)[0]?.fingerprint).toBe(fingerprintLayoutPayload(s0));

    // Rapid edits 2 & 3 within 3 minutes: zero extra entries created!
    clock += 90_000;
    const r2 = store.recordEdit(scope, s1, s2);
    expect(r2.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(1);

    clock += 90_000;
    const r3 = store.recordEdit(scope, s2, s3);
    expect(r3.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(1);

    // Advance 9m59s -> still within 10m window, not sealed yet.
    clock += LAYOUT_HISTORY_COOLDOWN_MS - 1_000;
    vi.advanceTimersByTime(LAYOUT_HISTORY_COOLDOWN_MS - 1_000);
    expect(store.getEntries(scope)).toHaveLength(1);
    expect(store.hasActiveSession(scope)).toBe(true);

    // Advance final 1s -> 10m cooldown elapses and seals s3 as "settled".
    clock += 1_000;
    vi.advanceTimersByTime(1_000);
    expect(store.hasActiveSession(scope)).toBe(false);
    const entries = store.getEntries(scope);
    expect(entries).toHaveLength(2);
    expect(entries[0]?.reason).toBe("settled");
    expect(entries[0]?.fingerprint).toBe(fingerprintLayoutPayload(s3));
    expect(entries[1]?.reason).toBe("pre_edit");
    expect(entries[1]?.fingerprint).toBe(fingerprintLayoutPayload(s0));

    // Fresh edit after cooldown starting from s3: does NOT push a duplicate pre_edit of s3.
    clock += 5_000;
    const s4 = makePayload("share");
    const r4 = store.recordEdit(scope, s3, s4);
    expect(r4.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(2);

    // Leaving page / switching scope seals s4 immediately.
    expect(store.sealSession(scope, s4, "settled")).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(3);
    expect(store.getEntries(scope)[0]?.fingerprint).toBe(fingerprintLayoutPayload(s4));

    store.dispose();
  });

  it("deduplicates canonical content across object key order, entry order, and revert-to-baseline edits", () => {
    const a: LayoutHistoryPayload = {
      publicOverrides: [
        {
          region_id: "core/navigation.sidebar-header",
          entries: [{ id: "core/navigation.search-chats", visibility: "hidden" }],
        },
        {
          region_id: "core/conversation.header",
          limit: 4,
          entries: [
            { id: "core/conversation.tasks", visibility: "more" },
            { id: "core/conversation.files", visibility: "hidden" },
          ],
        },
      ],
      sidebarPrefs: { order: ["home", "inbox"], shown: ["kb", "machines"], hidden: ["routines"] },
    };
    const b: LayoutHistoryPayload = {
      publicOverrides: [
        {
          region_id: "core/conversation.header",
          entries: [
            { id: "core/conversation.files", visibility: "hidden" },
            { id: "core/conversation.tasks", visibility: "more" },
          ],
          limit: 4,
        },
        {
          region_id: "core/navigation.sidebar-header",
          entries: [{ id: "core/navigation.search-chats", visibility: "hidden" }],
        },
      ],
      sidebarPrefs: { order: ["home", "inbox"], shown: ["machines", "kb"], hidden: ["routines"] },
    };

    expect(fingerprintLayoutPayload(a)).toBe(fingerprintLayoutPayload(b));
    expect(canonicalizeLayoutPayload(a)).toEqual(canonicalizeLayoutPayload(b));

    // Editing away from baseline and reverting back before leaving produces zero duplicate entry.
    const storage = makeMemoryStorage();
    let clock = 1_700_000_000_000;
    const store = createLayoutHistoryStore({ storage, now: () => clock });
    store.recordEdit("web:regular", a, makePayload("tasks"));
    clock += 1_000;
    store.recordEdit("web:regular", makePayload("tasks"), b);
    expect(store.sealSession("web:regular", b, "settled")).toBe(false);
    expect(store.getEntries("web:regular")).toHaveLength(1);
    store.dispose();
  });

  it("enforces the 6-snapshot cap per scope and isolates scopes independently", () => {
    const storage = makeMemoryStorage();
    let clock = 1_700_000_000_000;
    const store = createLayoutHistoryStore({ storage, now: () => clock });

    for (let i = 1; i <= 8; i++) {
      clock += 1_000;
      store.captureBeforeAction("web:regular", makePayload(`item-${i}`), "before_restore");
    }

    const regularEntries = store.getEntries("web:regular");
    expect(regularEntries).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES);
    expect(regularEntries[0]?.fingerprint).toBe(fingerprintLayoutPayload(makePayload("item-8")));
    expect(regularEntries[5]?.fingerprint).toBe(fingerprintLayoutPayload(makePayload("item-3")));

    // Other scopes remain isolated.
    expect(store.getEntries("web:compact")).toHaveLength(0);
    expect(store.getEntries("global")).toHaveLength(0);
    store.captureBeforeAction("web:compact", makePayload("compact-only"), "before_restore");
    expect(store.getEntries("web:compact")).toHaveLength(1);
    expect(store.getEntries("web:regular")).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES);

    // Removing one entry and clearing one scope leaves other scopes untouched.
    const toRemove = regularEntries[1]!.id;
    expect(store.removeEntry("web:regular", toRemove)).toBe(true);
    expect(store.getEntries("web:regular")).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES - 1);
    store.clearScope("web:regular");
    expect(store.getEntries("web:regular")).toHaveLength(0);
    expect(store.getEntries("web:compact")).toHaveLength(1);

    store.dispose();
  });

  it("survives storage unavailability, quota errors, and corrupted localStorage payloads without crashing", () => {
    // 1. Null storage falls back cleanly to in-memory cache.
    const memStore = createLayoutHistoryStore({ storage: null, now: () => 1000 });
    expect(memStore.captureBeforeAction("web:regular", makePayload("tasks"), "before_restore")).toBe(true);
    expect(memStore.getEntries("web:regular")).toHaveLength(1);
    memStore.dispose();

    // 2. Completely blocked setItem falls back to in-memory without throwing.
    const blockedStore = createLayoutHistoryStore({
      storage: makeMemoryStorage({ blockSet: true }),
      now: () => 2000,
    });
    expect(() =>
      blockedStore.captureBeforeAction("web:regular", makePayload("tasks"), "before_restore"),
    ).not.toThrow();
    expect(blockedStore.getEntries("web:regular")).toHaveLength(1);
    blockedStore.dispose();

    // 3. Quota limit trims oldest entries cleanly to fit.
    const tinyStorage = makeMemoryStorage({ maxBytes: 420 });
    let clock = 3000;
    const quotaStore = createLayoutHistoryStore({ storage: tinyStorage, now: () => clock });
    quotaStore.captureBeforeAction("web:regular", makePayload("one"), "before_restore");
    clock += 1000;
    quotaStore.captureBeforeAction("web:regular", makePayload("two"), "before_restore");
    expect(quotaStore.getEntries("web:regular").length).toBeGreaterThanOrEqual(1);
    quotaStore.dispose();

    // 4. Corrupted JSON in localStorage parses safely as empty.
    const corruptStorage = makeMemoryStorage();
    corruptStorage.setItem(`${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`, "{not valid json");
    const corruptStore = createLayoutHistoryStore({ storage: corruptStorage });
    expect(corruptStore.getEntries("web:regular")).toEqual([]);
    corruptStore.dispose();
  });

  it("builds atomic rollback ops for public overrides, adoptions, clears, and assistant-private saved prompts", () => {
    const scope = uIPlacementScope("web:regular");
    const customizedPublic = makePublicSnapshot([
      {
        region_id: uIPlacementRegionID("core/conversation.header"),
        scope,
        entries: [{ id: uIPlacementID("core/conversation.tasks"), visibility: "hidden" }],
        order: [uIPlacementID("core/conversation.files"), uIPlacementID("core/conversation.tasks")],
        limit: 2,
        variant: uIPlacementVariantID("compact"),
      },
      {
        region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
        scope,
        entries: [{ id: uIPlacementID("core/navigation.search-chats"), visibility: "hidden" }],
      },
    ]);

    // 1. Rollback from customized -> default emits clear_override ops for all leaves.
    const clearOps = buildRollbackOps(customizedPublic, scope, []);
    expect(clearOps).toEqual(
      expect.arrayContaining([
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          leaf: "visibility",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.files" },
          leaf: "order",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          leaf: "order",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header" },
          leaf: "limit",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header" },
          leaf: "variant",
        },
        {
          op: "clear_override",
          target: { region_id: "core/navigation.sidebar-header", id: "core/navigation.search-chats" },
          leaf: "visibility",
        },
      ]),
    );

    // 2. Rollback from default -> customized (including an adoptable entry) emits adopt_recommendation + set_* + move_before.
    const defaultPublic = makePublicSnapshot([]);
    const restoreOps = buildRollbackOps(defaultPublic, scope, [
      {
        region_id: "core/conversation.header",
        entries: [
          { id: "core/conversation.tasks", visibility: "hidden" },
          { id: "core/conversation.share", visibility: "pinned" },
          { id: "core/conversation.retired-entry", visibility: "hidden" },
        ],
        order: ["core/conversation.files", "core/conversation.tasks"],
        limit: 2,
        variant: "compact",
      },
    ]);
    expect(restoreOps[0]).toEqual({
      op: "adopt_recommendation",
      revision: "rev-1",
      recommendation_digest: "digest-1",
      confirmed: [
        {
          target: { region_id: "core/conversation.header", id: "core/conversation.share" },
          leaf: "binding",
        },
      ],
    });
    expect(restoreOps).toEqual(
      expect.arrayContaining([
        {
          op: "set_visibility",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          visibility: "hidden",
        },
        {
          op: "set_visibility",
          target: { region_id: "core/conversation.header", id: "core/conversation.share" },
          visibility: "pinned",
        },
        {
          op: "move_before",
          target: { region_id: "core/conversation.header", id: "core/conversation.files" },
          before_id: "core/conversation.tasks",
        },
        {
          op: "set_limit",
          target: { region_id: "core/conversation.header" },
          limit: 2,
        },
        {
          op: "set_variant",
          target: { region_id: "core/conversation.header" },
          variant: "compact",
        },
      ]),
    );
    expect(
      restoreOps.some(
        (op) => op.op !== "adopt_recommendation" && op.target.id === "core/conversation.retired-entry",
      ),
    ).toBe(false);

    // 3. Private saved prompts rollback stays strictly scoped to COMPOSER_SAVED_PROMPTS_REGION.
    const p1 = savedPromptPlacementID("prompt-a");
    const defaultPrivate = makePrivateSnapshot([]);
    const privateOps = buildPrivateRollbackOps(defaultPrivate, scope, {
      region_id: COMPOSER_SAVED_PROMPTS_REGION,
      entries: [{ id: p1, visibility: "pinned" }],
    });
    expect(privateOps).toEqual([
      {
        op: "set_visibility",
        target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: p1 },
        visibility: "pinned",
      },
    ]);

    // 4. buildScopeResetPlan aggregates all customized public regions in one atomic batch & isolates private/sidebar/overview.
    const customizedPrivate = makePrivateSnapshot([
      {
        region_id: COMPOSER_SAVED_PROMPTS_REGION,
        scope,
        entries: [{ id: p1, visibility: "pinned" }],
      },
    ]);
    const plan = buildScopeResetPlan({
      regions: WORKBENCH_REGIONS,
      publicSnapshot: customizedPublic,
      canWritePublic: true,
      privateSnapshot: customizedPrivate,
      canWritePrivate: true,
      privateItemIds: [p1],
      scope,
      sidebarCustomized: true,
      overviewCustomized: true,
    });
    expect(plan.publicRegionCount).toBe(2);
    expect(plan.publicOverrideCount).toBe(6);
    expect(plan.privateOverrideCount).toBe(1);
    expect(plan.sidebarCustomized).toBe(true);
    expect(plan.overviewCustomized).toBe(true);
    expect(plan.hasAnyCustomized).toBe(true);

    // 5. Payload capture + summary report exact region & override counts.
    const captured = captureLayoutHistoryPayload({
      publicSnapshot: customizedPublic,
      privateSnapshot: customizedPrivate,
      scope,
      managerId: "m-owner",
      sidebarPrefs: { order: ["home"], shown: ["kb"], hidden: [] },
      overviewPrefs: [{ section: "computers", hidden: true }],
    });
    expect(summarizeLayoutPayload(captured)).toEqual({
      publicRegions: 2,
      publicOverrides: 5,
      hasPrivateOverrides: true,
      hasSidebarCustom: true,
      hasOverviewCustom: true,
      regionIds: ["core/conversation.header", "core/navigation.sidebar-header"],
    });
  });

  it("partitions persisted layout history per sign-in and clears it on sign-out or account switch", () => {
    localStorage.clear();
    clearFeedCache();

    // Signed out: reads return empty and writes do not persist to shared localStorage.
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
    expect(
      layoutHistoryStore.captureBeforeAction("web:regular", makePayload("signed-out"), "before_restore"),
    ).toBe(false);
    expect(localStorage.length).toBe(0);

    // Account A signs in, starts an edit session, and captures snapshots under feedCacheScope/scopedKey.
    setPairedToken("token-account-a");
    const scopeA = feedCacheScope();
    expect(scopeA).not.toBeNull();
    const expectedKeyA = scopedKey(scopeA, `${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`);
    expect(expectedKeyA).not.toBeNull();

    expect(
      layoutHistoryStore.recordEdit("web:regular", makePayload("account-a-base"), makePayload("account-a-pending"))
        .capturedBaseline,
    ).toBe(true);
    expect(layoutHistoryStore.hasActiveSession("web:regular")).toBe(true);
    expect(layoutHistoryStore.getEntries("web:regular")).toHaveLength(1);
    expect(localStorage.getItem(expectedKeyA!)).not.toBeNull();

    // Account B signs in on the same browser: Account A's snapshots and pending session are fenced and cleared.
    setPairedToken("token-account-b");
    expect(layoutHistoryStore.hasActiveSession("web:regular")).toBe(false);
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
    expect(localStorage.getItem(expectedKeyA!)).toBeNull();
    // Sealing after account switch must not leak Account A's pending state into Account B.
    expect(layoutHistoryStore.sealSession("web:regular")).toBe(false);
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);

    // Account B saves its own snapshot cleanly.
    expect(
      layoutHistoryStore.captureBeforeAction("web:regular", makePayload("account-b-only"), "before_restore"),
    ).toBe(true);
    const scopeB = feedCacheScope();
    const expectedKeyB = scopedKey(scopeB, `${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`);
    expect(layoutHistoryStore.getEntries("web:regular")).toHaveLength(1);
    expect(localStorage.getItem(expectedKeyB!)).not.toBeNull();

    // Sign-out calls clearFeedCache(): removes Account B's persisted layout history immediately.
    localStorage.removeItem("persona.token");
    clearFeedCache();
    expect(localStorage.getItem(expectedKeyB!)).toBeNull();
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
  });
});
