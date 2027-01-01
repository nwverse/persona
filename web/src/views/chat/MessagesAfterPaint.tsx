// After-paint boundary for views/shell/chat/Messages.tsx (InjectedHint & MergedBubble):
// Lives under views/chat/ so the shell boundary rule keeps the same-domain views/chat -> views/shell/chat edge valid,
// while keeping Messages.tsx off app-first and prefetched via views/after-paint.tsx.
import { Suspense, type ComponentProps } from "react";
import { lazyPage } from "../../lib/lazy-page";
import { PartBoundary } from "../LazyPart";
import type * as MessagesMod from "../shell/chat/Messages";

const loadMessages = () => import("../shell/chat/Messages");
const LazyInjectedHint = lazyPage<ComponentProps<typeof MessagesMod.InjectedHint>>(() => loadMessages().then((m) => m.InjectedHint));
const LazyMergedBubble = lazyPage<ComponentProps<typeof MessagesMod.MergedBubble>>(() => loadMessages().then((m) => m.MergedBubble));

/** Injected system/approval hint row (shell/chat/Messages.tsx), prefetched after the first paint. */
export function InjectedHint(props: ComponentProps<typeof LazyInjectedHint>) {
  return (
    <PartBoundary afterPaint fallback={null}>
      <Suspense fallback={null}><LazyInjectedHint {...props} /></Suspense>
    </PartBoundary>
  );
}

/** Merged multi-part user bubble (shell/chat/Messages.tsx), prefetched after the first paint. */
export function MergedBubble(props: ComponentProps<typeof LazyMergedBubble>) {
  return (
    <PartBoundary afterPaint fallback={null}>
      <Suspense fallback={null}><LazyMergedBubble {...props} /></Suspense>
    </PartBoundary>
  );
}

export const preloadMessagesAfterPaint = () => Promise.all([LazyInjectedHint.preload(), LazyMergedBubble.preload()]);
