// What a local share-image export draws (#26108): the source types every entry hands the dialog. The entry that opens
// it (openShareImage, openShareMessage) is views/chat/share-image.ts, since it loads the ExportImage view and lib/ may not
// import views/ (core/no-panel-imports.lint.test.ts, #26208). A new kind of source adds its type here and its entry there.
import type { ForwardChat, ForwardPick } from "./forward";

/** Messages-based share source: single-message quick share or multi-select Picking. */
export interface ShareImageMessagesSource {
  kind: "messages";
  chat: ForwardChat;
  without: ForwardPick[];
  with: ForwardPick[];
  /** Initial state for "Include questions" (defaults to true when omitted). */
  initialInclude?: boolean;
  /** Optional sync hook (used by Picking to mirror toggle changes back to MessagePick). Return false to cancel. */
  onIncludeChange?: (on: boolean) => boolean | void;
}

/** Discriminated union for local share-image sources; PR 2 extends this with `kind: "selection"`. */
export type ShareImageSource = ShareImageMessagesSource;
