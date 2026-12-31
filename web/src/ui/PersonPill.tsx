import { useRef, useState } from "react";
import { resolvedPerson } from "../lib/people-lookup";
import { lazyOverlay } from "../views/LazyOverlay";
import { PersonAvatar } from "./PersonAvatar";

const LazyPersonCardPopover = lazyOverlay(() => import("./PersonCardPopover").then((m) => m.PersonCardPopover));

/** Inline person capsule: circular avatar + display name (never raw id/handle). Clicking opens a profile card popover. */
export function PersonPill({ query, fallback }: { query: string; fallback: string }) {
  const person = resolvedPerson(query);
  const [open, setOpen] = useState(false);
  const buttonRef = useRef<HTMLButtonElement>(null);

  if (!person) {
    return <span>{fallback}</span>;
  }

  const toggleExpanded = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.preventDefault();
    e.stopPropagation();
    setOpen((v) => !v);
  };

  return (
    <>
      <button
        ref={buttonRef}
        type="button"
        data-person-pill=""
        data-person-query={query}
        data-person-id={person.id}
        aria-haspopup="dialog"
        aria-expanded={open}
        title={person.handle ? `${person.name} (${person.handle})` : person.name}
        onClick={toggleExpanded}
        className="person-pill"
      >
        <PersonAvatar name={person.name} avatarURL={person.avatar_url} size={16} />
        <span className="person-pill-name">{person.name}</span>
      </button>
      {open && (
        <LazyPersonCardPopover
          person={person}
          anchorRef={buttonRef}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}
