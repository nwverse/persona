// A page of its own needs rules that the first screen's part of the stylesheet leaves out, so it waits for the whole file
// (lib/rest-styles.ts). When that and another try fail, it throws, and the page's own place says that it did not load,
// with a retry (PageBoundary).
import { type ReactNode, useEffect, useReducer, useState } from "react";
import { preloadRoute } from "../lib/lazy-page";
import { pageStyles, wholeStyles } from "../lib/rest-styles";
import { inWorkView, type Route } from "../lib/router";

/** Drawn by the first screen's own code (App.tsx), whose rules are all in the part: a chat never waits here. */
function drawnWithPart(route: Route): boolean {
  switch (route.name) {
    case "persona":
    case "persona-new":
    case "agent-list":
      return true;
    case "session":
    case "tab":
      return !inWorkView(route);
    default:
      return false;
  }
}

/** `route`: null for what stands in for any page (App.tsx Offline). */
export function WholeStyles({ route, loading, children }: { route: Route | null; loading: ReactNode; children: ReactNode }) {
  const due = route && !drawnWithPart(route) && wholeStyles() ? route : null;
  const [failure, setFailure] = useState<{ error: unknown } | null>(null);
  const [, draw] = useReducer((n: number) => n + 1, 0);
  useEffect(() => {
    if (!due) return;
    preloadRoute(due); // beside the stylesheet, not after it
    let live = true;
    Promise.resolve(pageStyles()).then(() => live && draw(), (error: unknown) => live && setFailure({ error }));
    return () => {
      live = false;
    };
  }, [due]);
  if (due && failure) throw failure.error;
  return due ? loading : children;
}
