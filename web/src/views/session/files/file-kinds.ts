// What a file's name says it is: the one table behind FileGlyph (file-glyph.tsx), so a file has the same icon and color
// in a message's link, the files panel, a file card and a search result. It loads after the first screen.
import { DELIMITED_EXTS, extOf, IMAGE_EXTS, WORKBOOK_EXTS } from "../../../lib/files";
import type { IconName } from "../../../ui/icons";

/** `color` only for what people look for among other files; without one the icon takes the color of its place. */
export interface FileKind {
  icon: IconName;
  color?: string;
}

/** A named color (`--hue-*`: kinds of things, never a state), with a tenth of ink so that it reads at 3:1 as an icon on
 *  every ground a file's name sits on (theme-contrast.test.ts). */
const hue = (name: string) => `color-mix(in srgb, var(--hue-${name}) 90%, var(--ink))`;

const FILE: FileKind = { icon: "file" };
const CODE: FileKind = { icon: "file-code" };
const KINDS: [FileKind, string[]][] = [
  [{ icon: "book", color: hue("red") }, ["pdf"]],
  // indigo, not blue: blue is Needs you's
  [{ icon: "file-text", color: hue("indigo") }, ["md", "markdown", "mdx", "mkd", "txt", "rst", "log", "rtf", "doc", "docx", "docm", "dot", "dotx", "odt", "pages", "wps", "wpd"]],
  [{ icon: "gallery-vertical-end", color: hue("orange") }, ["ppt", "pptx", "pptm", "pps", "ppsx", "potx", "odp", "key"]],
  [{ icon: "sheet", color: hue("green") }, [...DELIMITED_EXTS, ...WORKBOOK_EXTS]],
  [{ icon: "image", color: hue("teal") }, IMAGE_EXTS],
  [{ icon: "video", color: hue("purple") }, ["mp4", "mov", "m4v", "webm", "mkv", "avi"]],
  [{ icon: "audio-lines", color: hue("pink") }, ["mp3", "wav", "flac", "m4a", "aac", "ogg", "opus"]],
  [{ icon: "archive" }, ["zip", "gz", "tgz", "tar", "bz2", "xz", "zst", "7z", "rar", "jar", "whl", "dmg", "pkg", "iso", "deb", "rpm", "apk", "ipa"]],
  [{ icon: "type" }, ["woff", "woff2", "ttf", "otf"]],
  [{ icon: "globe" }, ["html", "htm"]],
  [{ icon: "terminal" }, ["sh", "bash", "zsh"]],
  [{ icon: "braces" }, ["json", "jsonl", "yml", "yaml", "toml", "plist", "xml", "ini", "env", "lock"]],
  [{ icon: "database" }, ["sql", "sqlite", "db"]],
  [FILE, ["exe", "bin", "dll", "so", "dylib", "a", "o", "class", "wasm", "dat"]],
];
const BY_EXT = new Map(KINDS.flatMap(([kind, exts]) => exts.map((ext) => [ext, kind] as const)));

/** The kind of a file by its name. A language is said by the name beside the icon, so every other extension is code; a
 *  name without one is a plain file. */
export function fileKind(name: string): FileKind {
  const ext = extOf(name);
  return ext ? (BY_EXT.get(ext) ?? CODE) : FILE;
}
