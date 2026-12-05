// @vitest-environment jsdom
// A question card in the shared card shell (#23278, as a decision is since #23243): its header says what it asks of you
// ("Question") and where it comes from — the question's own header when the card names no source — never the topic in
// the kind's place; its options are the decision's rows: a filled row each, the recommended one ringed, what an option
// leads to beside its label when it fits and on the next line when not, never cut, and no "›" (a press answers).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { PendingCards } from "./Interactions";
import { getState, reset, upsertSession, useStore } from "../../lib/store";
import { t } from "../../i18n";
import type { Interaction, Session } from "../../lib/types";
import { loadPages } from "../../lib/lazy-page";

await loadPages();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const longEffect = "Runs the whole smoke suite against staging first, which takes about twenty minutes, then ships if it passes";
const question = {
  id: "ix_shell_question",
  machine_id: "box",
  session_id: "agent",
  kind: "question",
  tool_name: "AskUserQuestion",
  can_cancel: true,
  questions: [{
    header: "Deploy",
    question: "Ship to staging first, or straight to production?",
    multi_select: false,
    options: [
      { label: "Staging first", description: longEffect },
      { label: "Straight to production", description: "Skips staging, live tonight" },
    ],
    recommend: "Staging first",
  }],
} as unknown as Interaction;

function Dock() {
  const interactions = useStore((s) => s.interactions);
  return <PendingCards interactions={interactions} answered={[]} narrow={false} keyboard={false} onDismissKeyboard={() => {}} />;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  upsertSession({ machine_id: "box", session_id: "agent", title: "Deploy agent", status: "idle", state: "needs_you", capabilities: { read: true, send: true, approve: true } } as Session);
  Object.assign(getState(), { interactions: [question], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

const options = () => [...host.querySelectorAll<HTMLButtonElement>("button[data-tap-answer]")];

describe("a question card in the shared card shell", () => {
  it("says it is a question in its header, then what it is about, not the topic in the kind's place", () => {
    act(() => root.render(<Dock />));
    const card = host.querySelector<HTMLElement>("[data-pending-card]")!;
    const header = card.querySelector<HTMLElement>(".text-label")!;
    expect(header.textContent).toContain(t("chat-interactions.question"));
    // no source named on the card: the question's own header stands after the kind
    expect(header.textContent).toContain("Deploy");
    expect(card.textContent).toContain("Ship to staging first, or straight to production?");
  });

  it("draws its options as the decision's rows: filled, the recommended one ringed, no trailing mark", () => {
    act(() => root.render(<Dock />));
    const [first, second] = options();
    expect(first.className).toContain("min-h-11");
    expect(first.className).toContain("bg-field");
    expect(first.className).toContain("ring-status-needs");
    expect(second.className).not.toContain("ring-status-needs");
    // a press answers: nothing at the row's end says "opens"
    expect(first.querySelector("svg")).toBeNull();
  });

  it("keeps where an option leads whole: beside its label when it fits, wrapped on the next line when not, never cut", () => {
    act(() => root.render(<Dock />));
    const [first] = options();
    const effect = [...first.querySelectorAll("span")].find((s) => s.textContent === longEffect)!;
    expect(effect).toBeDefined();
    expect(effect.className).not.toMatch(/line-clamp|truncate|basis-/);
    expect(effect.className).toContain("grow");
    expect(effect.parentElement!.className).toContain("flex-wrap");
  });
});
