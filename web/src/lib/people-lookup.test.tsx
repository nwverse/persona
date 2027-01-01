// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type FixtureString = string | { prefix: string; repeat: string; count: number };

function expandFixtureString(v: FixtureString): string {
  return typeof v === "string" ? v : v.prefix + v.repeat.repeat(v.count);
}

const peopleLookupBoundsFixture = JSON.parse(
  readFileSync(resolve(import.meta.dirname, "../../../spec/fixtures/people-lookup-bounds/cases.json"), "utf8"),
) as {
  version: number;
  client_wire_cases: {
    name: string;
    input: { supports_sourceless_uri: boolean; queries: FixtureString[] };
    expected: { wire_queries: FixtureString[] };
  }[];
};

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type HubHandler = (msg: Record<string, unknown>) => void;

const hub = vi.hoisted(() => ({
  apiMock: vi.fn(),
  handlers: new Map<string, Set<HubHandler>>(),
  features: ["people_lookup"] as string[],
}));

vi.mock("./api", async () => {
  const real = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...real,
    api: (...args: unknown[]) => hub.apiMock(...args),
    onCredentialChange: () => () => {},
  };
});

vi.mock("./store", async () => {
  const real = await vi.importActual<typeof import("./store")>("./store");
  return {
    ...real,
    getState: () => ({ ...real.getState(), features: [...hub.features] }),
    onHubEvent: (type: string, fn: HubHandler) => {
      let set = hub.handlers.get(type);
      if (!set) {
        set = new Set();
        hub.handlers.set(type, set);
      }
      set.add(fn);
      return () => {
        set?.delete(fn);
      };
    },
  };
});

import {
  askPeople,
  peopleLookupPrefixes,
  resetPeopleLookup,
  resolvedPerson,
  usePeopleLookup,
  usePeopleLookupPrefixes,
  type ResolvedPerson,
} from "./people-lookup";

function emitHub(type: string, msg: Record<string, unknown> = {}) {
  hub.handlers.get(type)?.forEach((fn) => fn(msg));
}

async function flush(ms = 120) {
  await act(async () => {
    await new Promise((r) => setTimeout(r, ms));
  });
}

function Probe({ queries }: { queries: string[] }) {
  const { resolvedQueries } = usePeopleLookup(true, queries);
  return <div data-resolved={resolvedQueries.join(",")} />;
}

describe("people-lookup reconnect cache invalidation", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    hub.apiMock.mockReset();
    hub.features = ["people_lookup"];
    resetPeopleLookup();
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetPeopleLookup();
  });

  it("clears positive cache and re-queries subscribed components on non-resumed hello", async () => {
    let providerEnabled = true;
    const alice: ResolvedPerson = {
      query: "@alice",
      extension: "github",
      contribution: "github",
      id: "alice",
      name: "Alice",
      handle: "@alice",
      source_label: "GitHub",
      has_card: true,
    };

    hub.apiMock.mockImplementation((path: string) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve(
          providerEnabled
            ? { available: true, providers: [{ extension: "github", contribution: "github", name: "GitHub" }] }
            : { available: false, providers: [] },
        );
      }
      if (path === "/people-lookup/resolve") {
        return Promise.resolve({ matches: providerEnabled ? [alice] : [] });
      }
      return Promise.resolve({});
    });

    const queries = ["@alice"];
    act(() => {
      root.render(<Probe queries={queries} />);
    });
    await flush();

    expect(resolvedPerson("@alice")?.name).toBe("Alice");
    expect(host.querySelector("[data-resolved]")?.getAttribute("data-resolved")).toBe("@alice");
    const callsAfterInitial = hub.apiMock.mock.calls.length;

    // A resumed hello replays missed broadcasts, so positive cache stays intact.
    act(() => {
      emitHub("hello", { resumed: true, event_stream: "s1" });
    });
    await flush();
    expect(resolvedPerson("@alice")?.name).toBe("Alice");
    expect(hub.apiMock.mock.calls.length).toBe(callsAfterInitial);

    // Disable provider while disconnected, then deliver a non-resumed hello.
    providerEnabled = false;
    act(() => {
      emitHub("hello", { resumed: false, event_stream: "s2" });
    });
    expect(resolvedPerson("@alice")).toBeUndefined();
    await flush();

    expect(resolvedPerson("@alice")).toBeUndefined();
    expect(host.querySelector("[data-resolved]")?.getAttribute("data-resolved")).toBe("");
    expect(hub.apiMock.mock.calls.filter(([p]) => p === "/people-lookup/state").length).toBeGreaterThanOrEqual(2);
  });

  it("invalidates positive cache for direct askPeople callers on non-resumed hello", async () => {
    let version = 1;
    hub.apiMock.mockImplementation((path: string) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({ available: true, providers: [{ extension: "github", contribution: "github", name: "GitHub" }] });
      }
      if (path === "/people-lookup/resolve") {
        return Promise.resolve({
          matches: [
            {
              query: "@bob",
              extension: "github",
              contribution: "github",
              id: "bob",
              name: `Bob v${version}`,
              source_label: "GitHub",
            },
          ],
        });
      }
      return Promise.resolve({});
    });

    askPeople(["@bob"]);
    await flush();
    expect(resolvedPerson("@bob")?.name).toBe("Bob v1");

    version = 2;
    emitHub("hello", { resumed: false });
    expect(resolvedPerson("@bob")).toBeUndefined();

    askPeople(["@bob"]);
    await flush();
    expect(resolvedPerson("@bob")?.name).toBe("Bob v2");
    expect(hub.apiMock.mock.calls.filter(([p]) => p === "/people-lookup/resolve")).toHaveLength(2);
  });

  it("publishes provider-declared prefixes from /people-lookup/state and clears them on reset", async () => {
    function PrefixProbe() {
      const prefixes = usePeopleLookupPrefixes(true);
      return <div data-prefixes={prefixes.join(",")} />;
    }
    hub.apiMock.mockImplementation((path: string) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({
          available: true,
          providers: [
            { extension: "custom-dir", contribution: "corp", name: "Corp", prefixes: ["Dir", "corp"] },
            { extension: "github", contribution: "github", name: "GitHub", prefixes: ["gh", "github"] },
          ],
        });
      }
      return Promise.resolve({});
    });

    act(() => {
      root.render(<PrefixProbe />);
    });
    await flush();

    expect(peopleLookupPrefixes()).toEqual(["corp", "dir", "gh", "github"]);
    expect(host.querySelector("[data-prefixes]")?.getAttribute("data-prefixes")).toBe("corp,dir,gh,github");

    act(() => {
      resetPeopleLookup();
    });
    expect(peopleLookupPrefixes()).toEqual([]);
  });

  it("falls back to bare IDs for source-less persona://person/<id> on older hubs and sends full URI on newer hubs", async () => {
    const sentBatches: string[][] = [];
    let supportsSourceless = false;
    hub.apiMock.mockImplementation((path: string, opts?: { json?: { queries?: string[] } }) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({
          available: true,
          ...(supportsSourceless ? { supports_sourceless_uri: true } : {}),
          providers: [{ extension: "larkx", contribution: "larkx", name: "Lark", prefixes: ["lark"] }],
        });
      }
      if (path === "/people-lookup/resolve") {
        const queries = opts?.json?.queries ?? [];
        sentBatches.push(queries);
        return Promise.resolve({
          matches: queries.map((q) => ({
            query: q,
            extension: "larkx",
            contribution: "larkx",
            id: "u_alice",
            name: "Alice",
            source_label: "Lark",
          })),
        });
      }
      return Promise.resolve({});
    });

    // Older hub (no supports_sourceless_uri): sends bare "alice" on the wire, caches under "persona://person/alice".
    askPeople(["persona://person/alice"]);
    await flush();
    expect(sentBatches).toEqual([["alice"]]);
    expect(resolvedPerson("persona://person/alice")?.name).toBe("Alice");
    expect(resolvedPerson("persona://person/alice")?.query).toBe("persona://person/alice");

    // Newer hub (supports_sourceless_uri: true): sends full "persona://person/alice" verbatim.
    sentBatches.length = 0;
    supportsSourceless = true;
    resetPeopleLookup();
    askPeople(["persona://person/alice"]);
    await flush();
    expect(sentBatches).toEqual([["persona://person/alice"]]);
    expect(resolvedPerson("persona://person/alice")?.name).toBe("Alice");

    // Direct askPeople callers with a 120-rune source-less URI:
    // - On an older hub, the bare 120-rune fallback fits within 128 runes and resolves.
    // - On a newer hub, the 137-rune wire URI is skipped individually without failing sibling queries.
    const longId120 = "u".repeat(120);
    const longUri = `persona://person/${longId120}`;

    sentBatches.length = 0;
    supportsSourceless = false;
    resetPeopleLookup();
    askPeople([longUri, "persona://person/alice"]);
    await flush();
    expect(sentBatches).toEqual([[longId120, "alice"]]);
    expect(resolvedPerson(longUri)?.query).toBe(longUri);
    expect(resolvedPerson("persona://person/alice")?.name).toBe("Alice");

    sentBatches.length = 0;
    supportsSourceless = true;
    resetPeopleLookup();
    askPeople([longUri, "persona://person/alice"]);
    await flush();
    expect(sentBatches).toEqual([["persona://person/alice"]]);
    expect(resolvedPerson(longUri)).toBeUndefined();
    expect(resolvedPerson("persona://person/alice")?.name).toBe("Alice");
  });

  it("replays every shared spec/fixtures/people-lookup-bounds client_wire case", async () => {
    expect(peopleLookupBoundsFixture.version).toBe(1);
    expect(peopleLookupBoundsFixture.client_wire_cases.length).toBeGreaterThan(0);

    for (const tc of peopleLookupBoundsFixture.client_wire_cases) {
      const sentBatches: string[][] = [];
      hub.apiMock.mockImplementation((path: string, opts?: { json?: { queries?: string[] } }) => {
        if (path === "/people-lookup/state") {
          return Promise.resolve({
            available: true,
            ...(tc.input.supports_sourceless_uri ? { supports_sourceless_uri: true } : {}),
            providers: [{ extension: "larkx", contribution: "larkx", name: "Lark", prefixes: ["lark"] }],
          });
        }
        if (path === "/people-lookup/resolve") {
          const queries = opts?.json?.queries ?? [];
          sentBatches.push(queries);
          return Promise.resolve({ matches: [] });
        }
        return Promise.resolve({});
      });
      resetPeopleLookup();
      askPeople(tc.input.queries.map(expandFixtureString));
      await flush();
      expect(sentBatches, tc.name).toEqual([tc.expected.wire_queries.map(expandFixtureString)]);
    }
  });
});
