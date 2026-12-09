// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { chatLines, type ChatLinesOptions } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ReplyModelLabel, replyModelText } from "./ReplyModel";
import { SegmentView } from "./SegmentView";

// The model that wrote a reply, under it (#26534): quiet by name, "Switched to …" after a switch, loud when it is not
// the model picked; a switch is never a message the owner typed. Tests run in zh-Hans.
const user = (seq: number, text: string): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text });
const said = (seq: number, model: string, text: string): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text, model });
const switched = (seq: number, model: string): Item => ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: `Set model to ${model}`, model_switch: model });
const ROUTED = "model_api/seed-serving-dev-test-20261128";
const ORCHESTRATOR = "gemini-pro-orchestrator-neon";
const ANSWERED = "gemini-4-neon-high";
const exchange = (seq: number, model: string): Item[] => [user(seq, `Question ${seq}`), said(seq + 1, model, `Answer ${seq}`)];
const replyModels = (items: Item[], opts?: ChatLinesOptions) =>
  chatLines(items, opts).flatMap((l) => l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []);

const draw = (items: Item[], asked?: string, replyModelAgent?: string) =>
  chatLines(items, { asked, replyModelAgent }).map((l) => (l.kind === "segment" ? renderToStaticMarkup(<SegmentView seg={l.seg} live={false} mid="m" sid="s" expandFold={async () => {}} />) : "")).join("");

describe("the reply's model label", () => {
  it("names the model that answered for people, quietly, its reported id on hover", () => {
    const html = renderToStaticMarkup(<ReplyModelLabel model={{ answered: ROUTED }} />);
    expect(html).toContain("Seed Serving Dev Test");
    expect(html).toContain(`title="${ROUTED}"`);
    expect(html).toContain('aria-haspopup="dialog"');
    expect(html).not.toContain("text-orange");
  });

  it("says plainly when the model that answered is not the one picked", () => {
    const model = { answered: ROUTED, picked: "seed-ultrafast[1m]", off: true };
    expect(replyModelText(model)).toBe(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Ultrafast" }));
    const html = renderToStaticMarkup(<ReplyModelLabel model={model} />);
    expect(html).toContain('role="note"');
    expect(html).toContain("text-orange");
    expect(html).toContain(t("chat-lines.reply_model_details"));
  });

  it("a conversation re-routed by its gateway: every reply since says so, the pick by its name", () => {
    const html = draw([...exchange(1, ROUTED), ...exchange(3, ROUTED)], "seed-ultrafast[1m]");
    expect(html.match(/data-reply-model="off"/g)).toHaveLength(2);
    expect(html).toContain("Seed Ultrafast");
  });

  it("a switch of the model is no message: the next reply says it", () => {
    const items = [user(1, "three places"), said(2, ROUTED, "Cascais"), switched(3, "seed-lite"), user(4, "which one"), said(5, "seed-lite-20261124-1", "Ericeira")];
    const lines = chatLines(items, { asked: "seed-lite" });
    expect(lines.some((l) => l.kind === "segment" && l.seg.user?.text.startsWith("/model"))).toBe(false);
    const notice = lines.find((l) => l.kind === "notice");
    expect(notice).toMatchObject({ onDivider: true });
    const html = draw(items, "seed-lite");
    expect(html).toContain('data-reply-model="switched"');
    expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
    // the reply before the switch: its own model, nothing compared (what was picked then is not known)
    expect(html).not.toContain('data-reply-model="off"');
    expect(html.indexOf("Seed Serving Dev Test")).toBeLessThan(html.indexOf("which one"));
  });

  it("the replies before a change nothing explains are not compared with the model asked for now", () => {
    const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2"), said(4, "claude-sonnet-5-5", "a2")];
    const lines = chatLines(items, { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }, { answered: "claude-sonnet-5-5", picked: "claude-sonnet-5-5" }]);
  });

  it("while the latest exchange has no reply yet, the model asked for may be the next one's: nothing is compared", () => {
    const lines = chatLines([user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2")], { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }]);
  });

  // An older conversation recorded the switch as Claude Code confirmed it ("Set model to `seed Lite`"): the same model
  // as "seed-lite", in another case and with Markdown around it. No warning, and never a name with backticks.
  it("a switch recorded as Claude Code confirmed it is the model that answered, not a mismatch", () => {
    for (const recorded of ["`seed Lite`", "seed Lite", "`seed Lite` and saved as your default for new sessions"]) {
      const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), switched(3, recorded), user(4, "q2"), said(5, "seed-lite", "a2"), user(6, "q3"), said(7, "passthrough/model_api/seed-lite", "a3")];
      for (const asked of [undefined, "seed-lite", "seed Lite"]) {
        const html = draw(items, asked);
        expect(html).not.toContain('data-reply-model="off"');
        expect(html).not.toContain("`");
        expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
      }
    }
    // the model the conversation was started with, as an older hub stored it: compared by what it names
    expect(draw([user(1, "q1"), said(2, "seed-lite", "a1")], "seed Lite")).not.toContain('data-reply-model="off"');
  });

  it("a real mismatch still says so, both models by their names", () => {
    const items = [user(1, "q1"), switched(2, "`seed Lite`"), user(3, "q2"), said(4, ROUTED, "a2")];
    const html = draw(items);
    expect(html).toContain('data-reply-model="off"');
    expect(html).toContain(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Lite" }));
    expect(html).not.toContain("`");
  });
});

describe("repeated Orchestrator reply models", () => {
  const orchestratedModels = (items: Item[], opts?: ChatLinesOptions) =>
    replyModels(items, { replyModelAgent: "agy", ...opts });
  const repeat = [...exchange(1, ANSWERED), ...exchange(3, ANSWERED)];
  const pair = { answered: ANSWERED, picked: ORCHESTRATOR };

  it("warns once for the same pair and opens both exact IDs from the quiet label", async () => {
    const html = draw(repeat, ORCHESTRATOR, "agy");
    expect(html.match(/data-reply-model="off"/g)).toHaveLength(1);
    expect(html).toContain('data-reply-model=""');
    const models = orchestratedModels(repeat, { asked: ORCHESTRATOR });
    expect(models).toEqual([{ ...pair, off: true }, pair]);

    const host = document.body.appendChild(document.createElement("div"));
    const root = createRoot(host);
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    try {
      await act(async () => root.render(<ReplyModelLabel model={models[1]!} />));
      const button = host.querySelector<HTMLButtonElement>('button[aria-haspopup="dialog"]');
      expect(button?.title).toBe(ANSWERED);
      await act(async () => {
        button?.click();
        await import("./ReplyModelDetail");
      });
      const detail = document.querySelector('[data-reply-model-detail][role="dialog"]');
      expect(Array.from(detail?.querySelectorAll("code") ?? [], (el) => el.textContent)).toEqual([ANSWERED, ORCHESTRATOR]);
      expect(detail?.querySelector('button[aria-label]')).not.toBeNull();
    } finally {
      await act(async () => root.unmount());
      host.remove();
      vi.unstubAllGlobals();
    }
  });

  it("keeps ordinary mismatch warnings when another runtime uses the same selected ID", () => {
    for (const replyModelAgent of ["claude", undefined]) {
      expect(replyModels(repeat, { asked: ORCHESTRATOR, replyModelAgent })).toEqual([
        { ...pair, off: true }, { ...pair, off: true },
      ]);
    }
  });

  it("warns at a new answering ID, even when the two reported IDs share a display identity", () => {
    const routed = `gateway/${ANSWERED}`;
    const models = orchestratedModels([...repeat, ...exchange(5, routed), ...exchange(7, routed)], { asked: ORCHESTRATOR });
    expect(models).toEqual([{ ...pair, off: true }, pair, { ...pair, answered: routed, off: true }, { ...pair, answered: routed }]);
  });

  it("starts a new warning on an explicit pick and keeps historical picks local to their era", () => {
    const next = "gemini-pro-orchestrator-carbon";
    const items = [switched(0, ORCHESTRATOR), ...repeat, switched(5, next), ...exchange(6, ANSWERED), ...exchange(8, ANSWERED)];
    expect(orchestratedModels(items, { asked: "another-model" })).toEqual([
      { ...pair, switched: ORCHESTRATOR, off: true },
      pair,
      { answered: ANSWERED, picked: next, switched: next, off: true },
      { answered: ANSWERED, picked: next },
    ]);
    expect(orchestratedModels([...repeat, switched(5, next)], { asked: next })).toEqual([
      { answered: ANSWERED },
      { answered: ANSWERED },
    ]);
  });

  it("does not apply the latest Orchestrator pick to earlier replies with a different answering model", () => {
    const previous = "gemini-4-hydrogen-low";
    const models = orchestratedModels([...exchange(1, previous), ...exchange(3, previous), ...exchange(5, ANSWERED), ...exchange(7, ANSWERED)], {
      asked: ORCHESTRATOR,
    });
    expect(models).toEqual([{ answered: previous }, { answered: previous }, { ...pair, off: true }, pair]);
  });

  it("does not carry the current pick over an engine change with the same answering model", () => {
    const handoff = '<persona-context kind="engine-switch" from="claude" to="agy">Handoff</persona-context>';
    const items = [...repeat, user(5, `${handoff}\n\nContinue here`), said(6, ANSWERED, "Continued"), ...exchange(7, ANSWERED)];
    expect(orchestratedModels(items, { asked: ORCHESTRATOR })).toEqual([
      { answered: ANSWERED }, { answered: ANSWERED }, { ...pair, off: true }, pair,
    ]);
  });

  it("keeps a warning after a reply without model evidence", () => {
    const uncredited: Item = { id: "a4#0", seq: 4, role: "assistant", kind: "text", text: "No recorded model" };
    const models = orchestratedModels([...exchange(1, ANSWERED), user(3, "Next question"), uncredited, ...exchange(5, ANSWERED)], { asked: ORCHESTRATOR });
    expect(models).toEqual([{ ...pair, off: true }, { ...pair, off: true }]);
  });

  it("keeps a recorded fallback loud on its exchange and later replies on that fallback", () => {
    const refusal: Item = {
      id: "n7#0", seq: 7, role: "system", kind: "notice", text: "Upstream refused",
      model_refusal: { subtype: "model_refusal_fallback", original_model: ORCHESTRATOR, fallback_model: ANSWERED, scope: "session" },
    };
    const items = [...repeat, ...exchange(5, ANSWERED), refusal, ...exchange(8, ANSWERED), ...exchange(10, ANSWERED)];
    expect(orchestratedModels(items, { asked: ORCHESTRATOR })).toEqual([
      { ...pair, off: true }, pair, { ...pair, off: true }, { ...pair, off: true }, { ...pair, off: true },
    ]);
    expect(chatLines(items, { asked: ORCHESTRATOR }).some((l) => l.kind === "notice" && l.item.model_refusal === refusal.model_refusal)).toBe(true);
    expect(orchestratedModels(repeat, { asked: ORCHESTRATOR, activeModelFallback: true })).toEqual([
      { ...pair, off: true }, { ...pair, off: true },
    ]);

    const later = [...items, ...exchange(12, "gemini-4-hydrogen-low"), ...exchange(14, ANSWERED), ...exchange(16, ANSWERED)];
    expect(orchestratedModels(later, { asked: ORCHESTRATOR }).slice(-2)).toEqual([{ ...pair, off: true }, pair]);
    expect(orchestratedModels([...later, switched(18, ORCHESTRATOR), ...exchange(19, ANSWERED), ...exchange(21, ANSWERED)]).slice(-2)).toEqual([
      { ...pair, switched: ORCHESTRATOR, off: true }, pair,
    ]);
  });
});
