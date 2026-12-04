import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

// Source-level wiring guards for the Dia/Mac regression that pure logic tests
// cannot reach: the content gate was AND-ing the unrelated text-selection
// floating-button switch, and the popup CTA closed unconditionally so a blocked
// or undelivered start looked like "button does nothing".
const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const content = readFileSync(join(root, "content.js"), "utf8");
const popup = readFileSync(join(root, "popup.js"), "utf8");

test("picker gate is independent of the text-selection floating-button switch", () => {
  // Slice the actual gate function body and forbid ANY reference to the
  // unrelated selection-button flag, so both the old `&& showSelectionButton
  // !== false` form and an equivalent `|| showSelectionButton === false` are
  // caught (mutation-verified).
  const start = content.indexOf("function annotationGateState()");
  assert.ok(start >= 0, "annotationGateState must exist");
  const body = content.slice(start, content.indexOf("function annotationAllowedOnPage", start));
  assert.ok(body.length > 0);
  assert.doesNotMatch(body, /showSelectionButton/);
  // The gate feeds only its own switch plus the URL decision (called directly or
  // through a local `gate` alias of PersonaAnnotationLogic.annotationGate).
  assert.match(body, /\b(?:annotationGate|gate)\(\{\s*annotateEnabled,\s*urlAllowed\s*\}\)/);
});

test("popup CTA closes only after res.ok and renders a retryable failure otherwise", () => {
  assert.match(popup, /if\s*\(\s*res\.ok\s*\)\s*\{[\s\S]{0,120}?window\.close\(\)/);
  assert.match(popup, /showPickerStatus/);
  assert.match(popup, /pickElementRetry/);
  // The old unconditional close inside the sendMessage callback is gone: there
  // must be no `() => { ... window.close() }` that ignores the response.
  assert.doesNotMatch(popup, /sendMessage\([^)]*startAnnotationFromPopup[\s\S]{0,200}?\(\)\s*=>\s*\{[^}]*window\.close\(\)/);
});
