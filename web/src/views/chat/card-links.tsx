// Web addresses in a waiting card's own plain words: its title, a question's body, an option's name and description.
// The chat already links a bare address in a message; a card's words are plain text, so this finds the addresses with
// the chat's own boundary (short-links.ts) and draws each as a link that opens where chat links open (lib/links.ts):
// a page of this app in place, any other site in a new tab. Only http(s) addresses are read, and nothing else in the
// words is read as Markdown.
import { Fragment, type ReactNode } from "react";
import { clickLink, linkHref, linkRoute } from "../../lib/links";
import { bareLinkParts, shortLinkLabel } from "./short-links";

/** Past this many characters an address shows its short label ("example.com/…/report"), the whole of it on hover. */
const LONG = 48;

/** The href a card draws for an address it read: undefined for one that is no link (unsafe, or not a web page). */
function cardHref(url: string): string | undefined {
  return linkRoute(url).kind === "none" ? undefined : linkHref(url);
}

/** Whether `text` holds an address drawn as a link (an option with one lays its button under its words, Choice.tsx). */
export function hasCardLinks(text: string | undefined): boolean {
  return Boolean(text) && bareLinkParts(text!).some((p) => p.url && cardHref(p.url));
}

/** `text` with each web address in it a link. `whole`: always the address as written, never its short label (words
 *  that will be sent for others to read show where every link goes). Text with no address comes back as it is. */
export function cardLinkWords(text: string, { whole = false }: { whole?: boolean } = {}): ReactNode {
  const parts = bareLinkParts(text);
  if (!parts.some((p) => p.url)) return text;
  return parts.map((p, i) => {
    const href = p.url && cardHref(p.url);
    if (!p.url || !href) return <Fragment key={i}>{p.text}</Fragment>;
    const url = p.url;
    const short = !whole && url.length > LONG ? shortLinkLabel(url) : url;
    return (
      // pointer-events-auto: an option's words let presses through to the button under them (Choice.tsx), not its links
      <a key={i} href={href} title={short === url ? undefined : url} target="_blank" rel="noopener noreferrer" data-card-link
        className="card-link pointer-events-auto" onClick={(e) => clickLink(e, url)}>
        {short}
      </a>
    );
  });
}
