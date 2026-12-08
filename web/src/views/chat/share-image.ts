// The lazy entry for local share-image export (#26108): the multi-select PickBar, single-message menus and selection
// toolbars all open the dialog through here. It lives in views/, not lib/, because it loads the ExportImage view, and
// lib/ may not import views/ (core/no-panel-imports.lint.test.ts, #26208). The source types stay in lib/share-image.ts.
// Only type imports at top level, so nothing of the dialog is on the first screen (FIRST_SCREEN_BUDGET); the dialog
// and html-to-image load on first use.
import type { ForwardChat, ForwardPick } from "../../lib/forward";
import type { ShareImageSource } from "../../lib/share-image";

/** Lazily loads `ExportImage` and opens the singleton share-image preview dialog. */
export async function openShareImage(source: ShareImageSource): Promise<void> {
  const { mountShareImage } = await import("./ExportImage");
  mountShareImage(source);
}

/** Computes a single message's `without` / `with` picks via `pickQuestions` and opens the share-image dialog. */
export async function openShareMessage(chat: ForwardChat, pick: ForwardPick): Promise<void> {
  const { singleMessagePicks } = await import("../../lib/pick-export");
  const { without, with: withQuestions } = singleMessagePicks(chat, pick);
  await openShareImage({ kind: "messages", chat, without, with: withQuestions });
}
