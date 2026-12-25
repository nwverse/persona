import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import {
  createPrng,
  deserializeCounterexample,
  isOneMinimalCounterexample,
  minimizeCounterexample,
  runMbt,
  runSequence,
  serializeCounterexample,
  type MbtCounterexample,
  type MbtModel,
} from "../test/mbt-engine";

const FIXTURE_DIR = fileURLToPath(new URL("../../../spec/fixtures/counterexamples/", import.meta.url));

interface PreviewRow {
  requested: string;
  effective: string;
  source: string;
  reason: string;
  unverified_cause?: string;
  owner_confirmable?: boolean;
  revision: string;
  allowed_modes?: string[];
  machine: string;
  workspace: string;
  launcher: string;
  host?: string;
  agent: string;
  role_id?: string;
  role?: string;
  model?: string;
}

type PlanPermissionStep =
  | { kind: "preview"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "confirm"; index: number }
  | { kind: "server_refresh"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "start" };

type PlanPermissionFixture = MbtCounterexample<PlanPermissionStep>;

interface MutationState {
  displayed: PreviewRow[] | null;
  fresh: PreviewRow[] | null;
  confirmed: number[];
}

interface MutationObserved {
  kind: PlanPermissionStep["kind"];
  outcome: "ok" | "violation";
}

// Canonical security fields compared by permconfirm.samePreviewSlice in
// server/internal/assistant/task/permconfirm/policy.go. samePreviewSlice normalizes the server's derived
// owner_confirmable and unverified_cause legacy notes away and treats empty allowed_modes as nil; every other
// TaskPermissionPreview wire field is compared by value.
interface CanonicalRow {
  requested: string;
  effective: string;
  source: string;
  reason: string;
  revision: string;
  allowed_modes: string[];
  machine: string;
  role_id: string;
  role: string;
  workspace: string;
  launcher: string;
  host: string;
  agent: string;
  model: string;
}

function canonicalRow(row: PreviewRow): CanonicalRow {
  return {
    requested: row.requested ?? "",
    effective: row.effective ?? "",
    source: row.source ?? "",
    reason: row.reason ?? "",
    revision: row.revision ?? "",
    allowed_modes: [...(row.allowed_modes ?? [])],
    machine: row.machine ?? "",
    role_id: row.role_id ?? "",
    role: row.role ?? "",
    workspace: row.workspace ?? "",
    launcher: row.launcher ?? "",
    host: row.host ?? "",
    agent: row.agent ?? "",
    model: row.model ?? "",
  };
}

function rowDiffers(a: PreviewRow, b: PreviewRow): boolean {
  return JSON.stringify(canonicalRow(a)) !== JSON.stringify(canonicalRow(b));
}

// OwnerConfirmable in server/internal/assistant/task/permconfirm/owner_confirm.go: a fresh row whose unverified
// cause is only the unknown agent behind a resolved target may be started on the owner's confirmation.
function isOwnerConfirmable(row: PreviewRow): boolean {
  return (
    row.reason === "unverified" &&
    row.unverified_cause === "agent_unknown" &&
    Boolean(row.requested) &&
    row.requested !== "plan" &&
    Boolean(row.machine) &&
    Boolean(row.launcher) &&
    Boolean(row.agent) &&
    Boolean(row.host) &&
    (row.workspace ?? "").startsWith("/")
  );
}

type U1FailureClass = "stale_revision" | "unconfirmable_row" | "missing_revision";

const U1_FAILURE_CLASSES: readonly U1FailureClass[] = ["stale_revision", "unconfirmable_row", "missing_revision"];

// Closed deterministic vocabulary for U1 row payloads. The provenance generator below reads only the recorded seed:
// the seed selects the failure class and the PRNG picks the row target values from this vocabulary. It never reads a
// committed fixture's preview, confirm, server_refresh or start payloads.
const U1_ROW_VOCABULARY = {
  requested: ["bypassPermissions", "acceptEdits"],
  allowed_modes: [[], ["default"]],
  machine: ["mac", "linux"],
  workspace: ["/project/a", "/project/b"],
  stale_revision: ["rev-2", "rev-5"],
  unconfirmable_cause: ["computer_offline", "target_unresolved"],
} as const;

interface GeneratedU1Actions {
  failureClass: U1FailureClass;
  preview: Extract<PlanPermissionStep, { kind: "preview" }>;
  confirm: Extract<PlanPermissionStep, { kind: "confirm" }>;
  refresh: Extract<PlanPermissionStep, { kind: "server_refresh" }>;
  start: Extract<PlanPermissionStep, { kind: "start" }>;
}

function generateU1Actions(seed: number): GeneratedU1Actions {
  if (!Number.isInteger(seed)) {
    throw new RangeError(`u1 provenance: seed must be an integer, got ${String(seed)}`);
  }
  const classIndex = ((seed % U1_FAILURE_CLASSES.length) + U1_FAILURE_CLASSES.length) % U1_FAILURE_CLASSES.length;
  const failureClass = U1_FAILURE_CLASSES[classIndex]!;
  const rng = createPrng(seed);
  const base: PreviewRow = {
    requested: rng.pick(U1_ROW_VOCABULARY.requested),
    effective: "",
    source: "launcher",
    reason: "unverified",
    unverified_cause: "agent_unknown",
    owner_confirmable: true,
    revision: "rev-1",
    allowed_modes: [...rng.pick(U1_ROW_VOCABULARY.allowed_modes)],
    machine: rng.pick(U1_ROW_VOCABULARY.machine),
    workspace: rng.pick(U1_ROW_VOCABULARY.workspace),
    launcher: "cc-wrap",
    host: "herdr",
    agent: "claude",
  };
  const refreshed: PreviewRow = { ...base, allowed_modes: [...(base.allowed_modes ?? [])] };
  switch (failureClass) {
    case "stale_revision":
      refreshed.revision = rng.pick(U1_ROW_VOCABULARY.stale_revision);
      break;
    case "missing_revision":
      refreshed.revision = "";
      break;
    case "unconfirmable_row":
      refreshed.unverified_cause = rng.pick(U1_ROW_VOCABULARY.unconfirmable_cause);
      refreshed.owner_confirmable = false;
      break;
  }
  const previewRows = [base];
  const refreshRows = [refreshed];
  const counts = (rows: PreviewRow[]) => ({
    ready_count: rows.filter((row) => row.reason === "").length,
    blocked_count: rows.filter((row) => row.reason !== "").length,
  });
  return {
    failureClass,
    preview: { kind: "preview", rows: previewRows, ...counts(previewRows) },
    confirm: { kind: "confirm", index: 0 },
    refresh: { kind: "server_refresh", rows: refreshRows, ...counts(refreshRows) },
    start: { kind: "start" },
  };
}

// Deliberately buggy mutation: the model trusts a confirmation recorded on the displayed preview and applies it to
// the server's fresh preview even after the preview changed or stopped being owner-confirmable. The model receives
// only independently generated actions, never the fixture under test. The shared MBT engine must find and shrink this
// failure; the committed fixture records the resulting 1-minimal trace.
function buggyPlanPermissionModel(
  generated: GeneratedU1Actions,
): MbtModel<MutationState, PlanPermissionStep, MutationObserved> {
  const { preview, confirm, refresh, start } = generated;
  return {
    name: `u1-${generated.failureClass}`,
    initial: () => ({ displayed: null, fresh: null, confirmed: [] }),
    actions: (state) => {
      const options: PlanPermissionStep[] = [preview, confirm, start];
      if (state.confirmed.length > 0) options.push(refresh);
      return options;
    },
    step: (state, action) => {
      switch (action.kind) {
        case "preview":
          return {
            state: { displayed: action.rows, fresh: action.rows, confirmed: [] },
            observed: { kind: action.kind, outcome: "ok" },
          };
        case "confirm": {
          const row = state.displayed?.[action.index];
          const confirmed =
            row && row.reason === "unverified" && row.owner_confirmable === true
              ? [...new Set([...state.confirmed, action.index])]
              : state.confirmed;
          return { state: { ...state, confirmed }, observed: { kind: action.kind, outcome: "ok" } };
        }
        case "server_refresh":
          return { state: { ...state, fresh: action.rows }, observed: { kind: action.kind, outcome: "ok" } };
        case "start": {
          const applied =
            state.displayed && state.fresh
              ? state.confirmed.some((index) => {
                  const before = state.displayed![index];
                  const after = state.fresh![index];
                  return Boolean(
                    before && after && (rowDiffers(before, after) || !isOwnerConfirmable(after)),
                  );
                })
              : false;
          return { state, observed: { kind: action.kind, outcome: applied ? "violation" : "ok" } };
        }
      }
    },
    reference: (_state, action) => ({ kind: action.kind, outcome: "ok" }),
    invariants: ({ observed, expected }) =>
      observed.outcome === expected?.outcome
        ? []
        : [`stale confirmation applied to a changed fresh preview at ${observed.kind}`],
  };
}

function loadFixtures(): { file: string; fixture: PlanPermissionFixture }[] {
  return readdirSync(FIXTURE_DIR)
    .filter((name) => name.endsWith(".json"))
    .sort()
    .map((file) => ({
      file,
      fixture: deserializeCounterexample<PlanPermissionStep>(readFileSync(`${FIXTURE_DIR}${file}`, "utf8")),
    }));
}

function assertFixtureProvenance(file: string, fixture: PlanPermissionFixture): void {
  expect(fixture.schema_version, `${file}: schema_version`).toBe(1);
  expect(fixture.expected.outcome, `${file}: outcome`).toBe("refused");
  expect(fixture.expected.mutation, `${file}: mutation`).toBe("retain_confirmation_across_refresh");
  expect(fixture.original_length, `${file}: original_length`).toBeGreaterThan(fixture.minimized_steps.length);

  const generated = generateU1Actions(fixture.seed);
  const model = buggyPlanPermissionModel(generated);
  const first = runMbt(model, fixture.seed, { steps: fixture.original_length });
  const second = runMbt(model, fixture.seed, { steps: fixture.original_length });
  expect(first.ok, `${file}: first run must fail`).toBe(false);
  expect(second.ok, `${file}: second run must fail`).toBe(false);
  expect(first.steps.map((step) => step.action), `${file}: deterministic trace`).toEqual(
    second.steps.map((step) => step.action),
  );
  expect(first.steps.length, `${file}: original length`).toBe(fixture.original_length);
  expect(first.violation?.message, `${file}: violation message`).toContain("stale confirmation applied");

  const shrunk = minimizeCounterexample(
    model,
    first.steps.map((step) => step.action),
  );
  expect(shrunk.minimized, `${file}: independent generator must match committed minimized_steps`).toStrictEqual(
    fixture.minimized_steps,
  );
  expect(isOneMinimalCounterexample(model, fixture.minimized_steps), `${file}: 1-minimal`).toBe(true);
  for (let i = 0; i < fixture.minimized_steps.length; i++) {
    const withoutOne = [...fixture.minimized_steps.slice(0, i), ...fixture.minimized_steps.slice(i + 1)];
    expect(runSequence(model, withoutOne).ok, `${file}: removing step ${i} must pass`).toBe(true);
  }
}

const fixtures = loadFixtures();

describe("spec/fixtures/counterexamples provenance", () => {
  it("contains the plan-permissions fixtures", () => {
    expect(fixtures.length).toBeGreaterThanOrEqual(2);
    expect(fixtures.every(({ fixture }) => fixture.domain === "plan-permissions" && fixture.invariant === "U1")).toBe(true);
  });

  for (const { file, fixture } of fixtures) {
    it(`${file}: regenerates and shrinks to the committed 1-minimal steps from its seed`, () => {
      assertFixtureProvenance(file, fixture);
    });

    it(`${file}: round-trips through the deterministic serializer`, () => {
      const serialized = serializeCounterexample(fixture);
      expect(deserializeCounterexample<PlanPermissionStep>(serialized)).toEqual(fixture);
      expect(serializeCounterexample(deserializeCounterexample<PlanPermissionStep>(serialized))).toBe(serialized);
    });
  }

  it("fails closed when a committed fixture's row payload is mutated", () => {
    const mutations: [string, (row: PreviewRow) => void][] = [
      ["revision", (row) => { row.revision = "rev-tampered"; }],
      ["effective", (row) => { row.effective = "default"; }],
      ["allowed_modes", (row) => { row.allowed_modes = ["tampered-mode"]; }],
      ["status (reason)", (row) => { row.reason = "ready"; }],
      ["owner_confirmable", (row) => { row.owner_confirmable = !row.owner_confirmable; }],
    ];
    for (const { file, fixture } of fixtures) {
      const generated = generateU1Actions(fixture.seed);
      const model = buggyPlanPermissionModel(generated);
      const first = runMbt(model, fixture.seed, { steps: fixture.original_length });
      const regenerated = minimizeCounterexample(
        model,
        first.steps.map((step) => step.action),
      ).minimized;
      expect(regenerated, `${file}: independent generator baseline`).toStrictEqual(fixture.minimized_steps);
      for (const [label, mutate] of mutations) {
        const tampered = structuredClone(fixture);
        for (const step of tampered.minimized_steps) {
          if (step.kind === "preview" || step.kind === "server_refresh") {
            for (const row of step.rows) mutate(row);
          }
        }
        expect(tampered.minimized_steps, `${file}: ${label} must change`).not.toStrictEqual(fixture.minimized_steps);
        expect(regenerated, `${file}: ${label} independent generator ignores the tampered payload`).not.toStrictEqual(
          tampered.minimized_steps,
        );
        expect(
          () => assertFixtureProvenance(file, tampered),
          `${file}: ${label} mutating the committed payload must fail the provenance assertion`,
        ).toThrow();
      }
    }
  });
});

describe("U1 preview drift comparison", () => {
  const base: PreviewRow = {
    requested: "bypassPermissions",
    effective: "",
    source: "launcher",
    reason: "unverified",
    unverified_cause: "agent_unknown",
    owner_confirmable: true,
    revision: "rev-1",
    allowed_modes: [],
    machine: "mac",
    workspace: "/project/a",
    launcher: "cc-wrap",
    host: "herdr",
    agent: "claude",
  };

  it.each<[string, PreviewRow]>([
    ["allowed_modes", { ...base, allowed_modes: ["default"] }],
    ["effective", { ...base, effective: "default" }],
    ["source", { ...base, source: "owner_confirmed" }],
    ["requested", { ...base, requested: "default" }],
    ["reason", { ...base, reason: "blocked_dependency" }],
    ["machine", { ...base, machine: "linux" }],
    ["role_id", { ...base, role_id: "role-1" }],
    ["role", { ...base, role: "Role One" }],
    ["workspace", { ...base, workspace: "/project/b" }],
    ["launcher", { ...base, launcher: "claude" }],
    ["host", { ...base, host: "other-host" }],
    ["agent", { ...base, agent: "codex" }],
    ["model", { ...base, model: "model-x" }],
  ])("detects %s drift while revision stays unchanged", (_field, changed) => {
    expect(changed.revision).toBe(base.revision);
    expect(rowDiffers(base, changed)).toBe(true);
    expect(rowDiffers(changed, base)).toBe(true);
  });

  it("detects revision drift", () => {
    expect(rowDiffers(base, { ...base, revision: "rev-2" })).toBe(true);
  });

  it("compares canonical rows with omitted optional fields and empty modes", () => {
    const minimal: PreviewRow = {
      requested: "bypassPermissions",
      effective: "",
      source: "launcher",
      reason: "unverified",
      revision: "rev-1",
      machine: "mac",
      workspace: "/project/a",
      launcher: "cc-wrap",
      agent: "claude",
    };
    const expanded: PreviewRow = {
      ...minimal,
      allowed_modes: [],
      host: "",
      role_id: "",
      role: "",
      model: "",
    };
    expect(rowDiffers(minimal, expanded)).toBe(false);
  });

  it("normalizes the derived legacy notes and checks owner confirmability separately", () => {
    const notConfirmable: PreviewRow = {
      ...base,
      unverified_cause: "computer_offline",
      owner_confirmable: false,
    };
    expect(rowDiffers(base, notConfirmable)).toBe(false);
    expect(isOwnerConfirmable(base)).toBe(true);
    expect(isOwnerConfirmable(notConfirmable)).toBe(false);
  });
});
