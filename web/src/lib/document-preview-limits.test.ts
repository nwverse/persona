import JSZip from "jszip";
import * as XLSX from "xlsx";
import { expect, it, vi } from "vitest";
import { compareDocumentLines, workbookUnits } from "./compare";
import { workbookSheets } from "./sheets";
import { deckHTML } from "./pptx";

it("hands parsers only stored entries rebuilt from an ordinary compressed archive", async () => {
  const { prepareDocumentArchive } = await import("./document-archive");
  const zip = new JSZip();
  zip.file("word/document.xml", "<report/>", { createFolders: false });
  const bytes = await zip.generateAsync({ type: "arraybuffer", compression: "DEFLATE" });
  expect(new DataView(bytes).getUint16(8, true)).toBe(8);
  const stored = await prepareDocumentArchive(bytes, new AbortController().signal);
  expect(new DataView(stored).getUint16(8, true)).toBe(0);
  expect(await (await JSZip.loadAsync(stored)).file("word/document.xml")!.async("string")).toBe("<report/>");
});

it("counts actual streamed output for a valid compressed entry", async () => {
  const { inflatePreviewEntry } = await import("./zip-range");
  const text = new TextEncoder().encode("Quarterly report");
  const compressed = new Uint8Array(await new Response(new Blob([text]).stream().pipeThrough(new CompressionStream("deflate-raw"))).arrayBuffer());
  expect(await inflatePreviewEntry(compressed, text.length - 1)).toBeNull();
  expect(await inflatePreviewEntry(compressed, text.length)).toEqual(text);
});

it("counts a reused slide background each time it enters the rendered frame", () => {
  const slide = { shapes: [], bgImage: "data:image/png;base64,iVBORw0KGgo=" };
  const deck = { width: 100, height: 100, slides: [slide] };
  const one = deckHTML(deck).length;
  expect(() => deckHTML({ ...deck, slides: [slide, slide] }, one)).toThrow();
  expect(deckHTML(deck, one)).toHaveLength(one);
});

it("checks both the largest part and the sum of ordinary Office parts before extraction", async () => {
  const { checkDocumentArchive } = await import("./document-archive");
  const zip = new JSZip();
  zip.file("report.xml", "<report/>");
  zip.file("notes.txt", "notes");
  const bytes = await zip.generateAsync({ type: "arraybuffer" });
  const limits = { entries: 2, partBytes: 9, totalBytes: 14 };
  expect(() => checkDocumentArchive(bytes, limits)).not.toThrow();
  for (const lower of [{ entries: 1 }, { partBytes: 8 }, { totalBytes: 13 }]) {
    expect(() => checkDocumentArchive(bytes, { ...limits, ...lower })).toThrow();
  }
});

it("accounts for cells across sheets before CSV conversion", () => {
  const sheet = XLSX.utils.aoa_to_sheet([["Team", "Total"], ["West", 12]]);
  const book = { SheetNames: ["May", "June"], Sheets: { May: sheet, June: sheet } };
  const csv = vi.fn(XLSX.utils.sheet_to_csv);
  const reader = { ...XLSX, utils: { ...XLSX.utils, sheet_to_csv: csv } };
  expect(() => workbookUnits(reader, book, 7)).toThrow();
  expect(csv.mock.calls.length).toBeLessThan(2);
  expect(workbookUnits(reader, book, 8)).toHaveLength(2);
});

it.each(["xlsx", "xlsb", "ods", "xls"] as const)("preserves a small %s workbook through the parser boundary", async format => {
  const { prepareWorkbookBytes } = await import("./document-archive");
  const sheet = XLSX.utils.aoa_to_sheet([["Month", "Sales"], ["June", 12]]);
  const workbook = { SheetNames: ["Summary"], Sheets: { Summary: sheet } };
  const bytes = XLSX.write(workbook, { type: "array", bookType: format, compression: true });
  const prepared = await prepareWorkbookBytes(bytes, format, new AbortController().signal);
  expect(workbookUnits(XLSX, XLSX.read(prepared, { type: "array", dense: true }))[0].lines).toEqual(["Month\tSales", "June\t12"]);
});

it.each([[13, 4], [26, 4, 0], [27, 4, 0, 0, 0]])("admits IWA copy tag %i at the decoded part and package limits", async (...copy) => {
  const { prepareWorkbookBytes } = await import("./document-archive");
  const may = Array.from(new TextEncoder().encode("May "));
  const frame = [0, 6 + copy.length, 0, 0, 11, 12, ...may, ...copy];
  const zip = new JSZip();
  zip.file("Index/Document.iwa", Uint8Array.from([...frame, ...frame]));
  zip.file("Index/Labels.iwa", Uint8Array.from(frame));
  const bytes = await zip.generateAsync({ type: "arraybuffer" });
  const prepare = (partBytes: number, totalBytes: number) => prepareWorkbookBytes(bytes, "numbers", new AbortController().signal, { partBytes, totalBytes });
  const prepared = await prepare(22, 33);
  const labels = await (await JSZip.loadAsync(prepared)).file("Index/Labels.iwa")!.async("uint8array");
  expect(labels).toEqual(Uint8Array.of(0, 13, 0, 0, 11, 40, ...new TextEncoder().encode("May May May")));
  await expect(prepare(21, 33)).rejects.toThrow();
  await expect(prepare(22, 32)).rejects.toThrow();
});

it("marks a row-limited preview and refuses to compare it as a complete workbook", () => {
  const sheet = XLSX.utils.aoa_to_sheet([["Total"], [12], [17]]);
  const book = { SheetNames: ["Sales"], Sheets: { Sales: sheet } };
  const bytes = XLSX.write(book, { type: "array", bookType: "xlsx" });
  const partial = XLSX.read(bytes, { type: "array", sheetRows: 2 });
  expect(workbookSheets(XLSX, partial)[0]).toMatchObject({ rows: [["Total"], ["12"]], cut: true });
  expect(() => workbookUnits(XLSX, partial)).toThrow();
});

it("declines document changes above the edit budget and retains a small diff", () => {
  const before = [{ label: "Report", lines: ["one", "two"] }];
  const after = [{ label: "Report", lines: ["one", "new"] }];
  expect(compareDocumentLines(before, after, 1)).toBeNull();
  expect(compareDocumentLines(before, after, 2)?.at(-1)).toMatchObject({ kind: "add", text: "new" });
});
