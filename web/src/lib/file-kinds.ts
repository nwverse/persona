// File kinds by extension: the listing glyph the first screen's path links draw (ui/PathLinks.tsx) and the lists the
// viewer reads (lib/files.ts viewKind).

import { extOf, IMAGE_EXTS } from "./file-paths";

/** Office documents drawn in the browser (docx-preview, lib/pptx.ts); the rest go through the machine's LibreOffice. */
export const OFFICE_RENDERED = ["docx", "docm", "dotx", "pptx", "pptm", "ppsx", "potx"];
export const OFFICE_CONVERTED = ["doc", "dot", "ppt", "pps", "rtf", "odt", "odp", "pages", "key", "wps", "wpd"];

/** Tables: delimited text, and workbooks SheetJS reads (lib/sheets.ts). */
export const DELIMITED_EXTS = ["csv", "tsv", "tab"];
export const WORKBOOK_EXTS = ["xlsx", "xlsm", "xlsb", "xls", "ods", "numbers"];

/** The icon family of a name in a listing. */
export function glyphOf(name: string): "image" | "doc" | "data" | "sheet" | "pdf" | "code" | "file" {
  const ext = extOf(name);
  if (IMAGE_EXTS.includes(ext)) return "image";
  if (["md", "markdown", "txt", "rst", "log", "rtf"].includes(ext)) return "doc";
  if (["json", "jsonl", "yml", "yaml", "toml", "plist", "xml", "ini", "env", "lock"].includes(ext)) return "data";
  if ([...DELIMITED_EXTS, ...WORKBOOK_EXTS].includes(ext)) return "sheet";
  if ([...OFFICE_RENDERED, ...OFFICE_CONVERTED].includes(ext)) return "doc";
  if (ext === "pdf") return "pdf";
  if (!ext || NOT_CODE_EXTS.includes(ext)) return "file";
  return "code";
}

/** Archives, installers, binaries, media and fonts: a plain file, not code (#4883: a .zip drew the <> glyph). */
const NOT_CODE_EXTS = [
  ...["zip", "gz", "tgz", "tar", "bz2", "xz", "zst", "7z", "rar", "dmg", "pkg", "iso", "deb", "rpm", "apk", "ipa", "jar", "whl"],
  ...["exe", "bin", "dll", "so", "dylib", "a", "o", "class", "wasm", "dat", "sqlite", "db"],
  ...["mp3", "wav", "flac", "m4a", "aac", "ogg", "opus", "mp4", "mov", "m4v", "webm", "mkv", "avi"],
  ...["woff", "woff2", "ttf", "otf"],
];
