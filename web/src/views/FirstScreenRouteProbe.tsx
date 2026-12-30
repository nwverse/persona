import type { ReactNode } from "react";
import { useLayoutEffect } from "react";

/**
 * Lives inside the existing Suspense boundary without a key. Its effect runs only when the current route content
 * actually commits; a suspended navigation therefore keeps routeReady false until its own page is drawn.
 */
export function FirstScreenRouteProbe({
  routeKey,
  onReady,
  children,
}: {
  routeKey: string;
  onReady: (routeKey: string) => void;
  children: ReactNode;
}) {
  useLayoutEffect(() => {
    onReady(routeKey);
  }, [routeKey, onReady]);
  return children;
}
