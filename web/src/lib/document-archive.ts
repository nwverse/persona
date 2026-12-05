import { findDirectory, inflatePreviewEntry, readDirectory } from "./zip-range";

import { DocumentPreviewLimit } from "./document-preview-limits";
import { prepareIwaPart } from "./workbook-iwa";

const ARCHIVE_LIMITS = { entries: 4096, partBytes: 8 << 20, totalBytes: 32 << 20 };

export function checkDocumentArchive(data: ArrayBuffer, limits = ARCHIVE_LIMITS) {
  const bytes = new Uint8Array(data);
  const directory = findDirectory(bytes.subarray(Math.max(0, bytes.length - 66 * 1024)));
  if (!directory || directory.count > limits.entries || directory.size > 2 << 20 || directory.offset + directory.size > bytes.length) throw new DocumentPreviewLimit();
  const entries = readDirectory(bytes.subarray(directory.offset, directory.offset + directory.size), directory.count);
  if (entries.length !== directory.count) throw new DocumentPreviewLimit();
  let total = 0;
  for (const entry of entries) {
    total += entry.size;
    if (entry.size > limits.partBytes || total > limits.totalBytes) throw new DocumentPreviewLimit();
  }
  return { entries, directoryStart: directory.offset };
}

export async function readDocumentZip(data: ArrayBuffer, signal: AbortSignal, limits = ARCHIVE_LIMITS, preparePart?: (name: string, payload: Uint8Array) => Uint8Array) {
  const { entries, directoryStart } = checkDocumentArchive(data, limits);
  const { default: JSZip } = await import("jszip");
  const result = new JSZip();
  const header = new DataView(data);
  let remaining = limits.totalBytes;
  for (const entry of entries) {
    signal.throwIfAborted();
    const { offset, method, name } = entry;
    if (!name || name.startsWith("/") || name.includes("\\") || name.split("/").includes("..") || Object.hasOwn(result.files, name)) throw new DocumentPreviewLimit();
    if (entry.encrypted || (method !== 0 && method !== 8) || offset + 30 > directoryStart || header.getUint32(offset, true) !== 0x04034b50 ||
        (header.getUint16(offset + 6, true) & 1) || header.getUint16(offset + 8, true) !== method) throw new DocumentPreviewLimit();
    const start = offset + 30 + header.getUint16(offset + 26, true) + header.getUint16(offset + 28, true);
    if (start + entry.compSize > directoryStart) throw new DocumentPreviewLimit();
    const raw = new Uint8Array(data, start, entry.compSize);
    const limit = Math.min(remaining, limits.partBytes, entry.size);
    const payload = method === 0 ? raw : await inflatePreviewEntry(raw, limit, signal);
    if (!payload || payload.length > limit || payload.length !== entry.size) throw new DocumentPreviewLimit();
    remaining -= payload.length;
    result.file(name, preparePart ? preparePart(name, payload) : payload, { dir: name.endsWith("/"), createFolders: false, compression: "STORE" });
  }
  return result;
}

export async function prepareDocumentArchive(data: ArrayBuffer, signal: AbortSignal) {
  const zip = await readDocumentZip(data, signal);
  return zip.generateAsync({ type: "arraybuffer", compression: "STORE" });
}

export async function prepareWorkbookBytes(data: ArrayBuffer, ext: string, signal: AbortSignal, iwaLimits: Pick<typeof ARCHIVE_LIMITS, "partBytes" | "totalBytes"> = ARCHIVE_LIMITS) {
  const bytes = new Uint8Array(data);
  if (bytes[0] === 0x50 && bytes[1] === 0x4b) {
    let remaining = iwaLimits.totalBytes;
    let hasIwa = false;
    const zip = await readDocumentZip(data, signal, ARCHIVE_LIMITS, (name, payload) => {
      if (!name.endsWith(".iwa")) return payload;
      const part = prepareIwaPart(payload, Math.min(remaining, iwaLimits.partBytes));
      remaining -= part.size;
      hasIwa = true;
      return part.bytes;
    });
    if (ext === "numbers" && !hasIwa) throw new DocumentPreviewLimit();
    return zip.generateAsync({ type: "arraybuffer", compression: "STORE" });
  }
  const compoundFile = [0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1].every((value, index) => bytes[index] === value);
  const biff = bytes[0] === 0x09 && [0x00, 0x02, 0x04, 0x08].includes(bytes[1]);
  if (ext === "xls" && (compoundFile || biff)) return data;
  throw new DocumentPreviewLimit();
}
