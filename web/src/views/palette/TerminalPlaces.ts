// ⌘K's ways to the Terminal page on one computer (docs/web/web.md "Terminal"): "Open terminal on <computer>" for each
// online one, found only by what is typed (an empty jump lists the page once, as the Terminal place), and listed in
// ⌘⇧P's commands. Search-only code: it arrives with the opened palette (SearchSupport.ts), outside its idle chunk.
import { t } from "../../i18n";
import { machineWithHub } from "../../lib/mesh";
import type { PaletteCommand, PlaceInput } from "../../lib/palette";
import type { Route } from "../../lib/router";
import type { Machine } from "../../lib/types";
import { placeWords } from "./PlaceWords";

const online = (machines: readonly Machine[]) => machines.filter((m) => m.online);

/** One place a computer: only with something typed (placeHits then keeps the ones it matches). */
export function terminalPlaces(machines: readonly Machine[], text: string): PlaceInput[] {
  if (!text.trim()) return [];
  const words = placeWords("shell");
  return online(machines).map((m) => ({
    key: `shell:${m.id}`,
    title: t("palette.open_terminal_on", { computer: machineWithHub(m.id, machines as Machine[]) }),
    icon: "terminal" as const,
    to: { name: "shell", mid: m.id } as Route,
    words,
  }));
}

/** The same as commands, under `section` (the global commands'). */
export function terminalCommands(machines: readonly Machine[], section: string, go: (to: Route) => void): PaletteCommand[] {
  const words = placeWords("shell");
  return online(machines).map((m) => ({
    id: `app:open-terminal:${m.id}`,
    title: t("palette.open_terminal_on", { computer: machineWithHub(m.id, machines as Machine[]) }),
    section,
    icon: "terminal" as const,
    keywords: words,
    run: () => go({ name: "shell", mid: m.id }),
  }));
}
