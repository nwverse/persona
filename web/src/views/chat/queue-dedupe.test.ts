// Cross-source dedupe for a mid-turn interjection: the transcript bubble that shows
// "Delivered, waiting for this step" and the same message's row in Session.queued are two
// deliveries of one input while the runtime's queue projection lags the transcript.
//
// Safety rule: when it cannot tell the two copies apart, it must show twice rather than hide a
// message that is still queued. Claims are one-to-one, bound to a row identity, and need
// ordering evidence (bubble and row must not first appear in the same snapshot).
import { describe, expect, it } from "vitest";
import type { ChatLine, UserMessage } from "../../lib/turns";
import {
  createClaimState,
  deliveredQueuedMessages,
  keepAfterVisibleMove,
  reconcileQueueClaims,
  sameWords,
  type ClaimRow,
  type DeliveredBubble,
} from "./queue-dedupe";

const msg = (text: string, extra: Partial<UserMessage> = {}): UserMessage => ({
  id: `u-${text}`,
  text,
  images: [],
  queued: true,
  contexts: [],
  ...extra,
});

const bubble = (text: string, key = `b-${text}`): DeliveredBubble => ({ key, message: msg(text) });
const row = (id: string, text: string): ClaimRow => ({ id, raw: text });

const segLine = (user: UserMessage): ChatLine => ({
  kind: "segment",
  id: `line-${user.id}`,
  live: true,
  seg: { id: `seg-${user.id}`, user, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] },
});

/** Render one tick with the given bubbles/rows; returns the hidden row ids. */
function tick(state: ReturnType<typeof createClaimState>, _n: number, bubbles: DeliveredBubble[], rows: ClaimRow[]) {
  return reconcileQueueClaims(state, bubbles, rows);
}

describe("sameWords prefix rule", () => {
  it("requires exact equality without a truncation marker", () => {
    expect(sameWords("帮我看看这个日志有没有报错", "帮我看看这个日志有没有报错，有的话修掉")).toBe(false);
  });

  it("accepts exact equality", () => {
    expect(sameWords("插话：结束时回复 done2", "插话：结束时回复 done2")).toBe(true);
  });

  it("accepts a prefix when the transcript side carries the hub cut note", () => {
    const long = "x".repeat(200);
    const clipped = `${long.slice(0, 120)}\n…（已截断，共 200 字节）`;
    expect(sameWords(clipped, long)).toBe(true);
  });

  it("accepts a prefix when the queue preview ends in an ellipsis", () => {
    const long = "y".repeat(200);
    const preview = `${long.slice(0, 120)}…`;
    expect(sameWords(preview, long)).toBe(true);
  });

  it("does not accept a short prefix below the minimum length even with an ellipsis", () => {
    expect(sameWords("好的…", "好的，继续")).toBe(false);
  });

  it("does not treat a normal sentence ending with … as a preview unless it is a prefix", () => {
    expect(sameWords("这是一个正常的句子结尾带省略号……", "这是另一条完全不同的内容")).toBe(false);
  });
});

describe("reconcileQueueClaims identity and ordering", () => {
  it("claims a row when the bubble arrives before the queue row", () => {
    const s = createClaimState();
    expect(tick(s, 1, [bubble("插话")], [])).toEqual(new Set());
    const hidden = tick(s, 2, [bubble("插话")], [row("r1", "插话")]);
    expect(hidden).toEqual(new Set(["r1"]));
  });

  it("claims a row when the queue row arrives before the bubble", () => {
    const s = createClaimState();
    tick(s, 1, [], [row("r1", "插话")]);
    const hidden = tick(s, 2, [bubble("插话")], [row("r1", "插话")]);
    expect(hidden).toEqual(new Set(["r1"]));
  });

  it("does not claim when bubble and row first appear in the same snapshot (page opened late)", () => {
    const s = createClaimState();
    const hidden = tick(s, 1, [bubble("插话")], [row("r1", "插话")]);
    expect(hidden).toEqual(new Set());
    // A later push that only re-sends the same row does not create ordering evidence.
    expect(tick(s, 2, [bubble("插话")], [row("r1", "插话")])).toEqual(new Set());
  });

  it("one bubble claims only its own row and never a second identical row", () => {
    const s = createClaimState();
    // r1 arrives first (queue projection), bubble arrives next: r1 is claimed.
    tick(s, 1, [], [row("r1", "再来一次")]);
    expect(tick(s, 2, [bubble("再来一次")], [row("r1", "再来一次")])).toEqual(new Set(["r1"]));
    // r2 (a second identical send) appears while r1 is still listed.
    const hidden = tick(s, 3, [bubble("再来一次")], [row("r1", "再来一次"), row("r2", "再来一次")]);
    expect(hidden).toEqual(new Set(["r1"]));
  });

  it("never re-binds a bubble after its claimed row left the queue, even to an identical new row", () => {
    const s = createClaimState();
    tick(s, 1, [], [row("r1", "再来一次")]);
    expect(tick(s, 2, [bubble("再来一次")], [row("r1", "再来一次")])).toEqual(new Set(["r1"]));
    // The hub clears r1 (taken by the turn); a second identical send is now the only queued row r2.
    const hidden = tick(s, 3, [bubble("再来一次")], [row("r2", "再来一次")]);
    expect(hidden).toEqual(new Set());
    // r2 is still visible on later renders: the old bubble must not claim it.
    expect(tick(s, 4, [bubble("再来一次")], [row("r2", "再来一次")])).toEqual(new Set());
  });

  it("two identical bubbles claim two distinct rows one-for-one", () => {
    const s = createClaimState();
    tick(s, 1, [], [row("r1", "再来一次")]);
    tick(s, 2, [bubble("再来一次", "b1")], [row("r1", "再来一次")]);
    // b2 arrives while r2 appears in the same push: ambiguous for b2, so r2 stays visible.
    const hidden = tick(s, 3, [bubble("再来一次", "b1"), bubble("再来一次", "b2")], [
      row("r1", "再来一次"), row("r2", "再来一次"),
    ]);
    expect(hidden).toEqual(new Set(["r1"]));
    // Even on later renders b2 cannot claim r2 because they first appeared together.
    expect(tick(s, 4, [bubble("再来一次", "b1"), bubble("再来一次", "b2")], [
      row("r1", "再来一次"), row("r2", "再来一次"),
    ])).toEqual(new Set(["r1"]));
  });

  it("keeps a longer queued message visible when only a shorter delivered prefix exists", () => {
    const s = createClaimState();
    tick(s, 1, [bubble("帮我看看这个日志有没有报错")], []);
    const hidden = tick(s, 2, [bubble("帮我看看这个日志有没有报错")], [
      row("r1", "帮我看看这个日志有没有报错，有的话修掉"),
    ]);
    expect(hidden).toEqual(new Set());
  });

  it("claims when the delivered text was clipped by the hub note", () => {
    const s = createClaimState();
    const long = "x".repeat(200);
    const clipped = `${long.slice(0, 120)}\n…（已截断，共 200 字节）`;
    tick(s, 1, [bubble(clipped)], []);
    const hidden = tick(s, 2, [bubble(clipped)], [row("r1", long)]);
    expect(hidden).toEqual(new Set(["r1"]));
  });

  it("claims when the queue preview itself is ellipsis-clipped", () => {
    const s = createClaimState();
    const long = "y".repeat(200);
    tick(s, 1, [bubble(long)], []);
    const hidden = tick(s, 2, [bubble(long)], [row("r1", `${long.slice(0, 120)}…`)]);
    expect(hidden).toEqual(new Set(["r1"]));
  });

  it("matches attachment counts and file kinds/paths", () => {
    const s = createClaimState();
    const withPhoto = msg("请看图片", {
      images: [{ id: "img#0", seq: 1, role: "user", kind: "image" } as UserMessage["images"][number]],
    });
    tick(s, 1, [{ key: "b1", message: withPhoto }], []);
    const hidden = tick(s, 2, [{ key: "b1", message: withPhoto }], [
      row("r1", "请看图片\n<attached_images>\n/path/to/a.png\n</attached_images>"),
    ]);
    expect(hidden).toEqual(new Set(["r1"]));

    const s2 = createClaimState();
    const withFile = msg("处理附件", {
      files: [{ kind: "file", path: "/tmp/a.pdf", name: "a.pdf" }],
    });
    tick(s2, 1, [{ key: "b2", message: withFile }], []);
    const hidden2 = tick(s2, 2, [{ key: "b2", message: withFile }], [
      row("r1", "处理附件 <persona-file kind=\"file\" path=\"/tmp/other.pdf\"/>"),
    ]);
    expect(hidden2).toEqual(new Set());
  });

  it("forgets the claim when the bubble disappears (turn ends) and can claim a new row later", () => {
    const s = createClaimState();
    tick(s, 1, [], [row("r1", "插话")]);
    expect(tick(s, 2, [bubble("插话")], [row("r1", "插话")])).toEqual(new Set(["r1"]));
    // Bubble note gone; row remains and becomes visible again.
    expect(tick(s, 3, [], [row("r1", "插话")])).toEqual(new Set());
    // The old row leaves; a new bubble arrives first, its matching row later: claim anew.
    tick(s, 4, [bubble("插话2", "b2")], []);
    const hidden = tick(s, 5, [bubble("插话2", "b2")], [row("r2", "插话2")]);
    expect(hidden).toEqual(new Set(["r2"]));
  });
});

describe("keepAfterVisibleMove", () => {
  it("maps display positions back to hub indices, keeping hidden rows fixed", () => {
    // Hub order [A=0 hidden, B=1, C=2]; visible display order B,C. Move C above B.
    expect(keepAfterVisibleMove([0, 1, 2], [1, 2], 1, 0)).toEqual([0, 2, 1]);
    expect(keepAfterVisibleMove([0, 1, 2], [1, 2], 0, 0)).toBeNull();
  });

  it("keeps a hidden row in the middle fixed while visible rows reorder", () => {
    // Hub [A=0 hidden, B=1, C=2 hidden, D=3]; visible display order B,D.
    expect(keepAfterVisibleMove([0, 1, 2, 3], [1, 3], 1, 0)).toEqual([0, 3, 2, 1]);
  });

  it("uses the current drag order when the user already reordered", () => {
    // Current order [2, 0, 1], row 0 hidden: visible display order is [2, 1].
    expect(keepAfterVisibleMove([2, 0, 1], [2, 1], 0, 1)).toEqual([1, 0, 2]);
  });
});

describe("deliveredQueuedMessages condition", () => {
  it("selects only live, empty-segment own queued messages", () => {
    const live = segLine(msg("live"));
    const done: ChatLine = {
      kind: "segment", id: "done", live: false,
      seg: { id: "done", user: msg("done"), steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] },
    };
    const withSteps: ChatLine = {
      kind: "segment", id: "steps", live: true,
      seg: {
        id: "steps", user: msg("steps"), steps: [{ kind: "tool" } as never],
        tools: 1, thoughts: 0, replies: 0, folds: [],
      },
    };
    expect(deliveredQueuedMessages([live, done, withSteps]).map((m: UserMessage) => m.text)).toEqual(["live"]);
  });
});
