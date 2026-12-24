import { act } from "react";
import { vi } from "vitest";

/** Types a word with an input method and accepts it with `key`, in each order browsers use: the keydown while composing,
 *  the 229 keydown, and (Safari) a plain keydown just after `compositionend`. The clock is held a second back meanwhile,
 *  so the next key is past the composition's tail. */
export async function acceptCandidate(el: Element, key = "Enter"): Promise<void> {
  const now = vi.spyOn(performance, "now").mockReturnValue(performance.now() - 1_000);
  const press = (init: KeyboardEventInit = {}) => act(async () => {
    el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }));
  });
  try {
    await act(async () => { el.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });
    await press({ isComposing: true });
    await press({ keyCode: 229 });
    await act(async () => { el.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });
    await press();
  } finally {
    now.mockRestore();
  }
}
