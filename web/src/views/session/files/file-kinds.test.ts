import { describe, expect, it } from "vitest";
import { OFFICE_CONVERTED, OFFICE_RENDERED } from "../../../lib/files";
import { fileKind } from "./file-kinds";

// Every extension the table names, with its icon and color ("": the color of its place).
const TABLE: [icon: string, color: string, exts: string][] = [
  ["book", "red", "pdf"],
  ["file-text", "indigo", "md markdown mdx mkd txt rst log rtf doc docx docm dot dotx odt pages wps wpd"],
  ["gallery-vertical-end", "orange", "ppt pptx pptm pps ppsx potx odp key"],
  ["sheet", "green", "csv tsv tab xlsx xlsm xlsb xls ods numbers"],
  ["image", "teal", "png jpg jpeg gif webp heic heif avif svg bmp tif tiff ico"],
  ["video", "purple", "mp4 mov m4v webm mkv avi"],
  ["audio-lines", "pink", "mp3 wav flac m4a aac ogg opus"],
  ["archive", "", "zip gz tgz tar bz2 xz zst 7z rar jar whl dmg pkg iso deb rpm apk ipa"],
  ["type", "", "woff woff2 ttf otf"],
  ["globe", "", "html htm"],
  ["terminal", "", "sh bash zsh"],
  ["braces", "", "json jsonl yml yaml toml plist xml ini env lock"],
  ["database", "", "sql sqlite db"],
  ["file", "", "exe bin dll so dylib a o class wasm dat"],
  ["file-code", "", "py go ts tsx js jsx swift rs kt java c cpp css ipynb diff"],
];

describe("fileKind", () => {
  it.each(TABLE)("%s %s: %s", (icon, color, exts) => {
    for (const ext of exts.split(" ")) for (const name of [`a.${ext}`, `/work/复习 资料.${ext.toUpperCase()}`]) {
      const kind = fileKind(name);
      expect([name, kind.icon, /--hue-([a-z]+)/.exec(kind.color ?? "")?.[1] ?? ""]).toEqual([name, icon, color]);
    }
  });

  it("gives a name without an extension the plain file", () => {
    for (const name of ["Makefile", "LICENSE", ".env", ".gitignore", ""]) expect(fileKind(name), name).toEqual({ icon: "file" });
  });

  it("tells every colored kind apart by its shape too", () => {
    const colored = [...new Set(TABLE.flatMap(([, , exts]) => exts.split(" ")).map((ext) => fileKind(`a.${ext}`)))].filter((kind) => kind.color);
    expect(colored).toHaveLength(7);
    expect(new Set(colored.map((kind) => kind.icon)).size).toBe(7);
  });

  it("knows every Office file the viewer opens as a document or slides", () => {
    for (const ext of [...OFFICE_RENDERED, ...OFFICE_CONVERTED]) expect(["file-text", "gallery-vertical-end"], ext).toContain(fileKind(`a.${ext}`).icon);
  });
});
