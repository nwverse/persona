// The words of a supervision message without its markup, for the parts of a chat that load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { replaceContextBlocks } from "../../lib/compatibility";
import { HEADER, INTRO } from "./supervision-prompt";

const MARKUP_LINE = /^<persona-supervision(?:-round)?(?:\s[^>\n]*)?\s*\/>$/u;

/** A digest no reader understands, as words for a person: its title and what follows the envelope written for the
 *  model, without context blocks or markers. Any other text loses only those. */
export function supervisionFallbackText(raw: string): { title?: string; body: string } {
  const lines = replaceContextBlocks(raw, () => "").trim().split(/\r?\n/u);
  let title: string | undefined;
  let body = lines;
  if (HEADER.test(lines[0] ?? "")) {
    title = lines[0];
    const marker = lines.findLastIndex((line, i) => i >= 1 && i <= 6 && MARKUP_LINE.test(line.trim()));
    body = lines.slice(marker >= 0 ? marker + 1 : lines[1]?.startsWith(INTRO) ? 2 : 1);
  }
  const text = body.filter((line) => !MARKUP_LINE.test(line.trim())).join("\n").replace(/\n{3,}/gu, "\n\n").trim();
  return { title, body: text };
}
