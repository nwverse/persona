// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { markFocus, restoreFocus } from "./focus";

// The page as main.ts draws it, reduced to the nodes that carry a class or a data attribute.
interface Page {
  open?: string; // the paragraph whose comments are open
  counts?: Record<string, number>;
  threads?: { id: string; quote?: boolean; replying?: boolean; busy?: boolean }[];
  overview?: string[];
  composer?: { busy?: boolean; text?: string; quote?: boolean } | null;
  popover?: boolean;
  named?: boolean;
  fab?: boolean;
  closeButton?: boolean;
  links?: HTMLElement[];
}

const SECTIONS = ["s1", "s2", 's"3'];

function node(tag: string, cls: string, ...children: (Node | null | undefined | false)[]): HTMLElement {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  n.append(...children.filter((c): c is Node => Boolean(c)));
  return n;
}
function button(cls: string, disabled = false): HTMLButtonElement {
  const b = node("button", cls) as HTMLButtonElement;
  b.type = "button";
  b.disabled = disabled;
  return b;
}
function composer(kind: "new" | "reply", opts: { busy?: boolean; text?: string; quote?: boolean } = {}): HTMLElement {
  const text = node("textarea", "review-composer-text") as HTMLTextAreaElement;
  text.value = opts.text ?? "";
  return node(
    "form",
    `review-composer review-composer-${kind}`,
    opts.quote && node("div", "review-quote-chip", button("review-icon-btn review-quote-chip-remove")),
    text,
    node("div", "review-actions", kind === "reply" && button("review-btn review-btn-quiet"), button("review-btn review-btn-primary", opts.busy || !text.value)),
  );
}

function draw(root: HTMLElement, page: Page) {
  const who = node("div", "review-who", button(`review-btn review-btn-quiet${page.named ? " review-who-name" : ""}`));
  if (page.popover) {
    who.append(node("div", "review-name-pop", node("form", "review-form", node("input", "review-input"), button("review-btn review-btn-quiet"), button("review-btn review-btn-primary"))));
  }
  const doc = node("article", "review-doc");
  SECTIONS.forEach((key, i) => {
    const block = node("div", `review-block${page.open === key ? " review-block-active" : ""}`);
    block.dataset.sectionKey = key;
    const body = node("div", "review-block-body", page.links?.[i]);
    block.append(body, button(`review-anchor-btn${page.counts?.[key] ? " review-anchor-btn-has" : ""}`));
    doc.append(block);
  });
  const head = node("div", "review-panel-head", page.open ? button("review-panel-back") : null, Boolean(page.open || page.closeButton) && button("review-icon-btn"));
  const body = node("div", "review-panel-body");
  for (const id of page.overview ?? []) {
    const item = button("review-overview-item");
    item.dataset.commentId = id;
    body.append(item);
  }
  for (const th of page.threads ?? []) {
    const card = node("div", "review-thread", th.quote && button("review-c-quote"));
    card.dataset.commentId = th.id;
    const reply = node("div", "review-c-reply");
    reply.dataset.commentId = `${th.id}-r1`;
    card.append(reply, th.replying ? composer("reply", { busy: th.busy, text: "a reply" }) : button("review-btn review-btn-quiet review-c-reply-btn"));
    body.append(card);
  }
  const panel = node("aside", "review-panel", head, body, page.composer ? composer("new", page.composer) : null);
  root.replaceChildren(node("header", "review-masthead", who), node("div", "review-layout", doc, panel), ...(page.fab ? [button("review-fab")] : []));
}

/** One step of the page: focus `from` in the page `before`, draw `after` the way render() does, and report where focus is. */
function redraw(before: Page, from: string, after: Page, caret?: [number, number]): Element | null {
  const root = document.getElementById("root")!;
  draw(root, before);
  const start = root.querySelector<HTMLElement>(from);
  if (!start) throw new Error(`nothing matches ${from}`);
  start.focus();
  expect(document.activeElement).toBe(start);
  if (caret) (start as HTMLTextAreaElement).setSelectionRange(caret[0], caret[1]);
  const mark = markFocus(root);
  draw(root, after);
  restoreFocus(root, mark);
  return document.activeElement;
}

const q = (selector: string) => document.querySelector(selector);

beforeEach(() => {
  document.body.innerHTML = '<div id="root"></div>';
});

describe("keyboard focus across a redraw of the shared review page", () => {
  it("is lost without the mark (what every action did before)", () => {
    const root = document.getElementById("root")!;
    draw(root, {});
    root.querySelector<HTMLElement>('[data-section-key="s2"] .review-anchor-btn')!.focus();
    draw(root, { open: "s2" });
    expect(document.activeElement).toBe(document.body);
  });

  it("stays on a paragraph's comment button when its comments open", () => {
    const at = redraw({}, '[data-section-key="s2"] .review-anchor-btn', { open: "s2", threads: [{ id: "c1" }], composer: {} });
    expect(at).toBe(q('[data-section-key="s2"] .review-anchor-btn'));
  });

  it("stays on the comment button when its first comment gives it a count", () => {
    const at = redraw({ open: "s1" }, '[data-section-key="s1"] .review-anchor-btn', { open: "s1", counts: { s1: 1 } });
    expect(at).toBe(q('[data-section-key="s1"] .review-anchor-btn'));
  });

  it("finds a paragraph whose key has a quote in it", () => {
    const at = redraw({}, '.review-block:nth-child(3) .review-anchor-btn', { open: 's"3' });
    expect(at).toBe(q(".review-block:nth-child(3) .review-anchor-btn"));
  });

  it("returns to the paragraph's comment button when its panel is closed", () => {
    const at = redraw({ open: "s2", threads: [{ id: "c1" }], composer: {} }, ".review-panel-head .review-icon-btn", {});
    expect(at).toBe(q('[data-section-key="s2"] .review-anchor-btn'));
  });

  it("returns to the paragraph's comment button from All comments", () => {
    const at = redraw({ open: "s1", threads: [{ id: "c1" }], composer: {} }, ".review-panel-back", { overview: ["c1"] });
    expect(at).toBe(q('[data-section-key="s1"] .review-anchor-btn'));
  });

  it("goes to the floating comments button when a phone's list is closed with no paragraph open", () => {
    const at = redraw({ overview: ["c1"], closeButton: true }, ".review-panel-head .review-icon-btn", { overview: ["c1"], fab: true });
    expect(at).toBe(q(".review-fab"));
  });

  it("goes into the sheet the floating comments button opens", () => {
    const at = redraw({ fab: true }, ".review-fab", { overview: ["c1"], closeButton: true });
    expect(at).toBe(q(".review-panel-head .review-icon-btn"));
  });

  it("follows a comment opened from the list to its card", () => {
    const at = redraw({ overview: ["c1", "c2"] }, '.review-overview-item[data-comment-id="c2"]', { open: "s1", threads: [{ id: "c1" }, { id: "c2", quote: true }], composer: {} });
    expect(at).toBe(q('.review-thread[data-comment-id="c2"] .review-c-quote'));
  });

  it("goes back to Reply when a reply is cancelled", () => {
    const open: Page = { open: "s1", threads: [{ id: "c1" }, { id: "c2", replying: true }] };
    const at = redraw(open, '.review-thread[data-comment-id="c2"] .review-btn-quiet', { open: "s1", threads: [{ id: "c1" }, { id: "c2" }], composer: {} });
    expect(at).toBe(q('.review-thread[data-comment-id="c2"] .review-c-reply-btn'));
  });

  it("keeps the caret in a reply while it is on its way", () => {
    const sending: Page = { open: "s1", threads: [{ id: "c1", replying: true, busy: true }] };
    const at = redraw({ open: "s1", threads: [{ id: "c1", replying: true }] }, ".review-composer-reply textarea", sending, [2, 5]) as HTMLTextAreaElement;
    expect(at).toBe(q(".review-composer-reply textarea"));
    expect([at.selectionStart, at.selectionEnd]).toEqual([2, 5]);
  });

  it("moves from Send to the text box while the button is off", () => {
    const at = redraw({ open: "s1", composer: { text: "hello" } }, ".review-composer-new .review-btn-primary", { open: "s1", composer: { text: "hello", busy: true } });
    expect(at).toBe(q(".review-composer-new textarea"));
  });

  it("keeps the caret in a new comment, and within a text that got shorter", () => {
    const at = redraw({ open: "s1", composer: { text: "hello there" } }, ".review-composer-new textarea", { open: "s1", composer: { text: "" } }, [6, 11]) as HTMLTextAreaElement;
    expect(at).toBe(q(".review-composer-new textarea"));
    expect([at.selectionStart, at.selectionEnd]).toEqual([0, 0]);
  });

  it("goes to the text box when the quote is removed", () => {
    const at = redraw({ open: "s1", composer: { quote: true } }, ".review-quote-chip-remove", { open: "s1", composer: {} });
    expect(at).toBe(q(".review-composer-new textarea"));
  });

  it("returns to the name button when the name popover closes, saved or not", () => {
    expect(redraw({ popover: true }, ".review-name-pop .review-btn-quiet", {})).toBe(q(".review-who > button"));
    expect(redraw({ popover: true }, ".review-name-pop input", { named: true })).toBe(q(".review-who > button"));
  });

  it("stays on the name button when it opens the popover or gets a name", () => {
    expect(redraw({}, ".review-who > button", { popover: true })).toBe(q(".review-who > button"));
    expect(redraw({}, ".review-who > button", { named: true })).toBe(q(".review-who > button"));
  });

  it("keeps a link of the document, whose node is moved into the new page", () => {
    const links = SECTIONS.map(() => {
      const a = document.createElement("a");
      a.href = "https://example.com/";
      return a;
    });
    const root = document.getElementById("root")!;
    draw(root, { links });
    links[1].focus();
    const mark = markFocus(root);
    draw(root, { links, open: "s1" });
    restoreFocus(root, mark);
    expect(document.activeElement).toBe(links[1]);
  });

  it("leaves focus alone when it was outside the page or the new page took it", () => {
    const root = document.getElementById("root")!;
    const outside = document.createElement("button");
    document.body.append(outside);
    draw(root, {});
    outside.focus();
    expect(markFocus(root)).toBeNull();

    root.querySelector<HTMLElement>('[data-section-key="s1"] .review-anchor-btn')!.focus();
    const mark = markFocus(root);
    draw(root, { open: "s1", composer: {} });
    root.querySelector<HTMLElement>(".review-composer-new textarea")!.focus();
    restoreFocus(root, mark);
    expect(document.activeElement).toBe(q(".review-composer-new textarea"));
  });

  it("does nothing when the page no longer has a place for it", () => {
    const root = document.getElementById("root")!;
    draw(root, { open: "s1", composer: {} });
    root.querySelector<HTMLElement>(".review-composer-new textarea")!.focus();
    const mark = markFocus(root);
    root.replaceChildren(node("section", "review-state"));
    restoreFocus(root, mark);
    expect(document.activeElement).toBe(document.body);
  });
});
