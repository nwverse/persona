import test from "node:test";
import assert from "node:assert/strict";
import "../lib/annotation-logic.js";

const A = globalThis.PersonaAnnotationLogic;

test("normalizeRect turns any drag direction into a positive clamped rect", () => {
  assert.deepEqual(A.normalizeRect({ x: 100, y: 120 }, { x: 40, y: 60 }, 1280, 800), {
    x: 40, y: 60, width: 60, height: 60,
  });
  assert.deepEqual(A.normalizeRect({ x: -50, y: 900 }, { x: 2000, y: -10 }, 1280, 800), {
    x: 0, y: 0, width: 1280, height: 800,
  });
  assert.equal(A.isUsefulRect({ width: 3, height: 100 }), false);
  assert.equal(A.isUsefulRect({ width: 20, height: 20 }), true);
});

test("cleanText collapses whitespace and truncates without splitting semantics", () => {
  assert.equal(A.cleanText("  a\n\t b   c "), "a b c");
  assert.equal(A.cleanText("x".repeat(200), 10).endsWith("…"), true);
});

test("formatAnnotationMessage builds an escaped annotation context for regions", () => {
  const text = A.formatAnnotationMessage({
    title: 'T "q"',
    url: "https://example.com/a",
    comment: "look here",
    kind: "region",
    target: { rect: { x: 10, y: 20, width: 300, height: 120 } },
  });
  assert.match(text, /<persona-context kind="annotation"/);
  assert.match(text, /title="T &quot;q&quot;"/);
  assert.match(text, /url="https:\/\/example\.com\/a"/);
  assert.match(text, /Viewport rect: x=10, y=20, width=300, height=120/);
  assert.match(text, /Annotation target: dragged region/);
  assert.ok(text.endsWith("look here"));
});

test("formatAnnotationMessage includes element descriptors and escapes body", () => {
  const text = A.formatAnnotationMessage({
    title: "T",
    url: "https://example.com",
    kind: "element",
    comment: "",
    target: {
      tag: "button", id: "go", classes: "btn primary", role: "button",
      ariaLabel: "Go", name: "", type: "submit", href: "",
      selector: "button#go", text: "Go", rect: { x: 1, y: 2, width: 80, height: 30 },
    },
  });
  assert.match(text, /Element: <button> id="go" class="btn primary"/);
  assert.match(text, /Aria-label: Go/);
  assert.match(text, /Selector: button#go/);
  assert.match(text, /Visible text: Go/);
  // No comment -> context block alone, no trailing blank body.
  assert.equal(text.endsWith("</persona-context>"), true);
});

test("describeElement returns null for non-elements and reads basic fields", () => {
  assert.equal(A.describeElement(null), null);
  // Minimal element stub (the pure function only touches guarded DOM APIs).
  const el = {
    nodeType: 1, tagName: "A", id: "link1",
    classList: ["nav", "primary"],
    getAttribute: (k) => ({ role: "", "aria-label": "Open", name: "", type: "" })[k] ?? null,
    innerText: " Hello ",
    getBoundingClientRect: () => ({ x: 0, y: 0, width: 10, height: 10 }),
  };
  const info = A.describeElement(el);
  assert.equal(info.tag, "a");
  assert.equal(info.id, "link1");
  assert.equal(info.classes, "nav.primary");
  assert.equal(info.ariaLabel, "Open");
  assert.equal(info.text, "Hello");
  assert.deepEqual(info.rect, { x: 0, y: 0, width: 10, height: 10 });
});
