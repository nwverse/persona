import { memo, useEffect, useState, type ComponentType } from "react";
import { reportBoundary } from "../lib/error-hook";
import type { LazyPageComponent } from "../lib/lazy-page";
import { isChunkError } from "./PageBoundary";

/** A lazy part of the sidebar drawn only once its chunk is in, never suspending: a Suspense there would hold the
 *  sidebar's other updates (a navigation) while it loads. A chunk that will not load is reported, `Failed` stands in for
 *  it, and the next mount asks again. */
export function drawnWhenIn<P extends object>(Content: LazyPageComponent<P>, report: string, Failed?: ComponentType) {
  return memo(function DrawnWhenIn(props: P) {
    const [ready, setReady] = useState(Content.ready);
    const [failed, setFailed] = useState(false);
    useEffect(() => {
      if (ready) return;
      let live = true;
      Content.preload().then(
        () => live && setReady(true),
        (error: unknown) => {
          reportBoundary(error, report, isChunkError(error));
          if (live) setFailed(true);
        },
      );
      return () => {
        live = false;
      };
    }, [ready]);
    return ready ? <Content {...props} /> : failed && Failed ? <Failed /> : null;
  });
}
