// How the web names a session's space where it draws one (docs/integrations/terminal.md §19): the computer's home space,
// the user's own shells, is "My terminals", never the label its node gives it. The hub marks that space's sessions
// (`space_role: "home"`), so no client tells it by its label: a workspace herdr itself calls "~" is an ordinary one. Any
// other space goes by the name its host gives it. What identifies a space (pins, mutes, folds, the space page's address,
// a rename's starting text) keeps the host's name: those are not drawn.
import { t } from "../i18n";
import type { Session } from "./types";

/** The session runs in its computer's home space (My terminals). */
export const homeSession = (s: Pick<Session, "space_role">) => s.space_role === "home";

/** A session's space as drawn: My terminals for the home space, else the host's name (undefined when it has none). */
export function spaceLabel(s: Pick<Session, "space_name" | "space_role">): string | undefined {
  return homeSession(s) ? t("lib-terminals.my_terminals") : s.space_name;
}

/** A group of one space's sessions as drawn (the sidebar's spaces, keyed by the host's name): My terminals for the home
 *  space. */
export function spaceGroupLabel(sp: { name: string; sessions: readonly Pick<Session, "space_role">[] }): string {
  return sp.sessions.some(homeSession) ? t("lib-terminals.my_terminals") : sp.name;
}
