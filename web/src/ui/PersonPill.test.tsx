// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetPeopleLookup, type PeopleLookupCard, type ResolvedPerson } from "../lib/people-lookup";
import { forgetMarkdown } from "./markdown-cache";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const apiMock = vi.fn();
const navigateMock = vi.fn();
let hubFeatures = new Set<string>(["people_lookup"]);

vi.mock("../lib/api", async () => {
  const real = await vi.importActual<typeof import("../lib/api")>("../lib/api");
  return {
    ...real,
    api: (...args: unknown[]) => apiMock(...args),
    onCredentialChange: () => () => {},
  };
});

vi.mock("../lib/router", async () => {
  const real = await vi.importActual<typeof import("../lib/router")>("../lib/router");
  return {
    ...real,
    navigate: (...args: unknown[]) => navigateMock(...args),
  };
});

vi.mock("../lib/store", async () => {
  const real = await vi.importActual<typeof import("../lib/store")>("../lib/store");
  return {
    ...real,
    getState: () => ({ ...real.getState(), features: [...hubFeatures] }),
    onHubEvent: () => () => {},
  };
});

vi.mock("../lib/url-sign", () => ({
  useSignedURL: (path: string | undefined) => path,
}));

import { Markdown } from "./Markdown";

async function flush(ms = 120) {
  await act(async () => {
    await new Promise((r) => setTimeout(r, ms));
  });
}

describe("Markdown inline person pills and profile card popover", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    apiMock.mockReset();
    navigateMock.mockReset();
    hubFeatures = new Set(["people_lookup"]);
    resetPeopleLookup();
    forgetMarkdown();
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetPeopleLookup();
    forgetMarkdown();
  });

  it("does not fire people_lookup requests while streaming", async () => {
    act(() => {
      root.render(<Markdown text="Please check with `alice_chen` and @octocat" streaming />);
    });
    await flush(120);
    expect(apiMock).not.toHaveBeenCalled();
    expect(host.querySelector("[data-person-pill]")).toBeNull();
  });

  it("resolves matched handles into avatar + display name pills, preserves unmatched code, and opens/closes profile card", async () => {
    const matches: ResolvedPerson[] = [
      {
        query: "alice_chen",
        extension: "larkx",
        contribution: "larkx",
        id: "u_alice",
        name: "Alice Chen",
        handle: "alice_chen",
        subtitle: "Product Engineering",
        avatar_url: "/api/v1/avatars/larkx/YWxpY2U",
        source_label: "Lark",
        card_fields: [{ label: "Department", value: "Product Engineering" }],
        has_card: true,
      },
      {
        query: "@octocat",
        extension: "github",
        contribution: "github",
        id: "octocat",
        name: "The Octocat",
        handle: "@octocat",
        subtitle: "GitHub",
        avatar_url: "/api/v1/avatars/github/b2N0b2NhdA",
        url: "https://github.com/octocat",
        source_label: "GitHub",
        has_card: false,
      },
      {
        query: "dir:octocat",
        extension: "custom-dir",
        contribution: "corp",
        id: "octocat",
        name: "Dir Octocat",
        handle: "dir:octocat",
        subtitle: "Corp",
        avatar_url: "/api/v1/avatars/custom-dir/b2N0b2NhdA",
        source_label: "Corp",
        has_card: false,
      },
    ];
    const fullCard: PeopleLookupCard = {
      found: true,
      extension: "larkx",
      contribution: "larkx",
      id: "u_alice",
      name: "Alice Chen",
      handle: "alice_chen",
      subtitle: "Product Engineering",
      avatar_url: "/api/v1/avatars/larkx/YWxpY2U",
      source_label: "Lark",
      card_fields: [
        { label: "Department", value: "Product Engineering" },
        { label: "Email", value: "alice_chen@example.com" },
      ],
      actions: [
        { kind: "copy_id", label: "Copy ID", value: "alice_chen" },
      ],
    };

    apiMock.mockImplementation((path: string, opts?: { json?: { queries?: string[] } }) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({
          available: true,
          providers: [
            { extension: "custom-dir", contribution: "corp", name: "Corp", prefixes: ["dir"] },
            { extension: "github", contribution: "github", name: "GitHub", prefixes: ["github", "gh"] },
            { extension: "larkx", contribution: "larkx", name: "Lark", prefixes: ["lark"] },
          ],
        });
      }
      if (path === "/people-lookup/resolve") {
        const wanted = new Set(opts?.json?.queries ?? []);
        return Promise.resolve({ matches: matches.filter((m) => wanted.has(m.query)) });
      }
      if (path === "/people-lookup/card") {
        return Promise.resolve(fullCard);
      }
      return Promise.resolve({});
    });

    act(() => {
      root.render(
        <Markdown text="Sync with `alice_chen`, `dir:octocat`, @octocat, and keep `return`, `localhost:8080`, and `plain_var` as code." />,
      );
    });

    await flush(200);

    const pills = [...host.querySelectorAll<HTMLButtonElement>("[data-person-pill]")];
    expect(pills).toHaveLength(3);

    // Displays real display `name`, NOT raw id/handle.
    expect(pills[0].textContent).toBe("Alice Chen");
    expect(pills[0].textContent).not.toContain("u_alice");
    expect(pills[0].querySelector("img")?.getAttribute("src")).toContain("/api/v1/avatars/larkx/YWxpY2U");

    expect(pills[1].textContent).toBe("Dir Octocat");
    expect(pills[1].getAttribute("data-person-query")).toBe("dir:octocat");

    expect(pills[2].textContent).toBe("The Octocat");
    expect(pills[2].querySelector("img")?.getAttribute("src")).toContain("/api/v1/avatars/github/b2N0b2NhdA");

    // Unmatched code tokens remain ordinary <code> elements.
    const remainingCode = [...host.querySelectorAll("code")].map((el) => el.textContent);
    expect(remainingCode).toEqual(["return", "localhost:8080", "plain_var"]);

    // Clicking pill opens the profile card popover and loads on-demand details.
    await act(async () => {
      pills[0].click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => {
      expect(document.body.querySelector("[data-testid='person-card-popover']")).not.toBeNull();
    });
    const popover = document.body.querySelector<HTMLElement>("[data-testid='person-card-popover']");
    expect(popover).not.toBeNull();
    expect(popover?.textContent).toContain("Alice Chen");
    expect(popover?.textContent).toContain("alice_chen");
    expect(popover?.textContent).toContain("Lark");
    await vi.waitFor(() => {
      expect(popover?.textContent).toContain("alice_chen@example.com");
    });

    // Pressing Escape dismisses the popover.
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.body.querySelector("[data-testid='person-card-popover']")).toBeNull();

    // Clicking outside also dismisses the popover.
    await act(async () => {
      pills[2].click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => {
      expect(document.body.querySelector("[data-testid='person-card-popover']")?.textContent).toContain("The Octocat");
    });

    await act(async () => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    expect(document.body.querySelector("[data-testid='person-card-popover']")).toBeNull();
  });

  it("renders provider-declared shorthands (including uppercase/@ variants) through StreamChunk after streaming finishes", async () => {
    const dirAlice: ResolvedPerson = {
      query: "dir:alice",
      extension: "custom-dir",
      contribution: "corp",
      id: "u_alice",
      name: "Alice Dir",
      handle: "dir:alice",
      source_label: "Corp",
      has_card: false,
    };
    apiMock.mockImplementation((path: string, opts?: { json?: { queries?: string[] } }) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({
          available: true,
          supports_sourceless_uri: true,
          providers: [{ extension: "custom-dir", contribution: "corp", name: "Corp", prefixes: ["dir"] }],
        });
      }
      if (path === "/people-lookup/resolve") {
        const wanted = new Set(opts?.json?.queries ?? []);
        return Promise.resolve({ matches: wanted.has("dir:alice") ? [dirAlice] : [] });
      }
      return Promise.resolve({});
    });

    const md = "First paragraph.\n\nPlease check with `DIR:@alice` and keep `localhost:8080` as code.";
    // Start in streaming mode so Markdown locks into the StreamChunk path (streamed.current = true).
    act(() => {
      root.render(<Markdown text={md} streaming />);
    });
    await flush(120);
    expect(apiMock).not.toHaveBeenCalled();
    expect(host.querySelector("[data-person-pill]")).toBeNull();

    // Streaming settles: still rendered via StreamChunk; normalized `DIR:@alice` -> `dir:alice` must become a pill.
    act(() => {
      root.render(<Markdown text={md} streaming={false} />);
    });
    await flush(200);

    const pills = [...host.querySelectorAll<HTMLButtonElement>("[data-person-pill]")];
    expect(pills).toHaveLength(1);
    expect(pills[0].querySelector(".person-pill-name")?.textContent).toBe("Alice Dir");
    expect(pills[0].getAttribute("data-person-query")).toBe("dir:alice");
    const remainingCode = [...host.querySelectorAll("code")].map((el) => el.textContent);
    expect(remainingCode).toEqual(["localhost:8080"]);
  });

  it("navigates to /messages/source/<source>/<conversation_id> when clicking open_chat", async () => {
    const match: ResolvedPerson = {
      query: "alice_chen",
      extension: "larkx",
      contribution: "larkx",
      id: "u_alice",
      name: "Alice Chen",
      handle: "alice_chen",
      source_label: "Lark",
      has_card: false,
      actions: [
        { kind: "open_chat", label: "Message", messaging_source: "larkx", user_id: "u_alice" },
      ],
    };
    apiMock.mockImplementation((path: string, opts?: { method?: string }) => {
      if (path === "/people-lookup/state") {
        return Promise.resolve({
          available: true,
          providers: [{ extension: "larkx", contribution: "larkx", name: "Lark" }],
        });
      }
      if (path === "/people-lookup/resolve") {
        return Promise.resolve({ matches: [match] });
      }
      if (path === "/messaging/larkx/users/u_alice/chat" && opts?.method === "POST") {
        return Promise.resolve({ conversation_id: "c_dm_42" });
      }
      return Promise.resolve({});
    });

    act(() => {
      root.render(<Markdown text="Ping `alice_chen`" />);
    });
    await flush(150);

    const pill = host.querySelector<HTMLButtonElement>("[data-person-pill]");
    expect(pill).not.toBeNull();
    await act(async () => {
      pill!.click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => {
      expect(document.body.querySelector("[data-testid='person-card-popover']")).not.toBeNull();
    });
    const popover = document.body.querySelector<HTMLElement>("[data-testid='person-card-popover']")!;
    const msgButton = [...popover.querySelectorAll("button")].find((b) => b.textContent?.includes("Message"));
    expect(msgButton).toBeDefined();

    await act(async () => {
      msgButton!.click();
    });
    await vi.waitFor(() => {
      expect(navigateMock).toHaveBeenCalledWith("/messages/source/larkx/c_dm_42");
    });
    expect(document.body.querySelector("[data-testid='person-card-popover']")).toBeNull();
  });
});
