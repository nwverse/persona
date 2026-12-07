// A To-dos address once To-dos has split into Personal To-dos and Tasks (#24893): it opens the matching page in its
// place (lib/todos-split.ts), replacing the address so Back does not come back to it; with the split off, To-dos.
import { useEffect, type ReactNode } from "react";
import { navigate, type Route } from "../lib/router";
import { todosSplitTarget, useTodosSplit } from "../lib/todos-split";

export function TodosSplitGate({ route, children }: { route: Extract<Route, { name: "todos" }>; children: ReactNode }) {
  const split = useTodosSplit();
  const { id, view, manager } = route;
  useEffect(() => {
    if (!split) return;
    const asked = new AbortController();
    todosSplitTarget({ name: "todos", id, view, manager }, asked.signal).then(
      (to) => asked.signal.aborted || navigate(to, true),
      () => {},
    );
    return () => asked.abort();
  }, [split, id, view, manager]);
  return split ? null : children;
}
