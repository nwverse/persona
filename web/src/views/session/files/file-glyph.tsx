// Chat links, the files panel, file cards and the palette share these glyphs. Keep them apart from parts.tsx (#17321).
import { onDemand } from "../../../lib/on-demand";
import { Icon } from "../../../ui/icons";

/** The table of icons by file type, off the first screen: it loads with the first file drawn. */
export const fileKinds = onDemand(() => import("./file-kinds"));

/** A file's icon in the color of its kind, or a folder's. Until the table is in it is an empty frame of its size, so
 *  nothing moves when it comes. An `inline` one goes before a link's words; a kind without a color takes the place's. */
export function FileGlyph({ name, dir, size = 16, inline, className = "shrink-0 text-ink-3" }: { name: string; dir?: boolean; size?: number; inline?: boolean; className?: string }) {
  const kinds = fileKinds.useModule(!dir);
  const kind = dir ? { icon: "folder", color: undefined } : kinds?.fileKind(name);
  return <Icon name={kind?.icon ?? ""} size={size} className={inline ? "path-link-glyph" : className} style={kind?.color ? { color: kind.color, opacity: 1 } : undefined} />;
}
