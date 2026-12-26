// An agent's words are Markdown. Places that show them as they are (a one-line preview, a two-line clamp) take the
// text without its markup: no #, list markers, quote marks, ** / __ / ~~ / `, a link as its text. Marks a clip left
// unpaired (the session list's last_text is cut at 200 characters) are dropped too. Code keeps its words.

const CODE_SPAN = /(`+)([\s\S]*?[^`])\1(?!`)/g;
const HELD = /(\d+)/g;
// Paths (contain a slash) and dotted filenames are literal tokens: their __ / ~~ runs are name characters, not
// emphasis. Held before any markup cleanup so names such as ~/a~~b~~c or __init__.py survive untouched.
const LITERAL_TOKEN = /[A-Za-z0-9_.~-]+(?:\/[A-Za-z0-9_.~-]+)+|[A-Za-z0-9_.-]+\.[A-Za-z0-9]{1,8}/g;
const WORD_CHAR = /[\w]/;
const TAG = /<\/?[a-zA-Z][^<>]*>/g;
/** HTML's own tags alone: `List<String>` and `<me@example.com>` are words. */
const HTML_TAG = /<\/?(?:a|b|blockquote|br|code|details|div|em|h[1-6]|hr|i|img|kbd|li|mark|ol|p|pre|s|small|span|strong|sub|summary|sup|table|tbody|td|th|thead|tr|u|ul)(?:[\s/][^<>]*)?>/g;

function plainLine(line: string, tags = TAG): string {
  const held: string[] = [];
  const hold = (s: string) => `${held.push(s) - 1}`;
  return line
    .replace(CODE_SPAN, (_, __, code: string) => hold(code.trim()))
    // A preview clipped mid-code keeps an opening backtick with no close. Treat the rest of the line as code so
    // markers inside identifiers (src/__init__.py) are not rewritten.
    .replace(/`([^`\n]*)$/, (_, code: string) => hold(code.trim()))
    .replace(/<(https?:\/\/[^\s<>]+)>/g, (_, url: string) => hold(url))
    .replace(LITERAL_TOKEN, (token) => hold(token))
    .replace(/!?\[([^\]\n]*)\]\([^)\n]*\)/g, "$1")
    .replace(/\[([^\]\n]+)\]\[[^\]\n]*\]/g, "$1")
    .replace(/\*\*(?=\S)([^\n]*?\S)\*\*/g, "$1")
    // __ and ~~ only open emphasis at a word boundary, so doubled marks inside an identifier/path
    // (foo__bar__baz, foo~~bar~~baz) stay literal.
    .replace(/(^|[^\w])__(?=\S)([^\n]*?\S)__(?!\w)/g, "$1$2")
    .replace(/(^|[^\w])~~(?=\S)([^\n]*?\S)~~(?!\w)/g, "$1$2")
    .replace(/(^|[^\w*])\*(?=\S)([^*\n]*?\S)\*(?![\w*])/g, "$1$2")
    .replace(/(^|[^\w])_(?=\S)([^_\n]*?\S)_(?!\w)/g, "$1$2")
    // Unpaired stars/backticks are clipped markup and always removed.
    .replace(/\*{2,}|`+/g, "")
    // Leftover unpaired __ / ~~ are dropped only in prose/markup positions (not flanked by word characters on
    // both sides); real names such as foo__bar__baz keep their runs.
    .replace(/_{2,}|~{2,}/g, (run, offset: number, str: string) => {
      const before = str[offset - 1] ?? "";
      const after = str[offset + run.length] ?? "";
      return WORD_CHAR.test(before) && WORD_CHAR.test(after) ? run : "";
    })
    .replace(tags, "")
    .replace(/\\([!-/:-@[-`{-~])/g, "$1")
    .replace(HELD, (_, n: string) => held[+n]);
}

/** md's lines as plain text, blank ones, rules and a table's delimiter row dropped. `whole` keeps what the lines say by
 *  themselves: an item's number, bullet or box, fenced code as written, and words in angle brackets. Stops once it has
 *  `limit` characters, and reads no more than that of one line (cleaning a long one costs its length squared). */
function plainLines(md: string | undefined, whole: boolean, limit = Infinity): string[] {
  const lines: string[] = [];
  let fenced = false;
  let ownFence = false; // not one inside a quote: a `>` in it is code
  let length = 0;
  const add = (line: string) => {
    if (!line) return;
    lines.push(line);
    length += line.length + 1;
  };
  for (let line of (md ?? "").split("\n")) {
    if (length >= limit) break;
    const quoted: boolean = whole && !(fenced && ownFence) && /^\s*>/.test(line);
    if (quoted) line = line.replace(/^(?:\s*>)+\s?/, "");
    if (line.length > limit) {
      line = line.slice(0, limit).replace(/[*_~`]+$/, ""); // half a mark is none
      length = limit; // what follows the cut is not shown as if it came next
    }
    if (/^\s*(?:`{3,}|~{3,})/.test(line)) { // a fence: its code stays
      fenced = !fenced;
      ownFence = !quoted;
      continue;
    }
    if (whole && fenced) {
      add(line.trim());
      continue;
    }
    if (/^\s*(?:[-*_]\s*){3,}$/.test(line)) continue; // a rule
    if (/^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/.test(line) && line.includes("-") && line.includes("|")) continue; // a table's delimiter row
    line = line
      .replace(/^(?:\s*>)+\s?/, "")
      .replace(/^\s*#{1,6}\s+/, "")
      .replace(/\s+#+\s*$/, "");
    const item = /^\s*([-*+]|\d{1,9}[.)])\s+(?:\[([ xX])\]\s+)?/.exec(line);
    if (item) line = line.slice(item[0].length);
    if (/^\s*\|/.test(line)) line = line.replace(/^\s*\|/, "").replace(/\|\s*$/, "").replace(/\s*\|\s*/g, " · ");
    line = plainLine(line, whole ? HTML_TAG : TAG).replace(/\s+/g, " ").trim();
    add(whole && item && line ? `${item[2] ? (item[2] === " " ? "☐" : "☑") : /\d/.test(item[1]) ? item[1] : "•"} ${line}` : line);
  }
  return lines;
}

/** md as one line of plain text. */
export const plainMarkdown = (md: string | undefined): string => plainLines(md, false).join(" ");

/** md as plain text on its own lines (a quote's few lines), at most `limit` characters. */
export const plainMarkdownLines = (md: string | undefined, limit: number): string => plainLines(md, true, limit).join("\n").slice(0, limit);
