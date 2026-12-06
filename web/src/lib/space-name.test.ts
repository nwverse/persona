import { describe, expect, it } from "vitest";
import { t } from "../i18n";
import { homeSession, spaceGroupLabel, spaceLabel } from "./space-name";

// docs/integrations/terminal.md §19: the hub marks the home space's sessions; the web never tells it by a label
describe("a session's space as the web draws it", () => {
  it("says My terminals for the home space, whatever the node calls it", () => {
    const home = { space_name: "Persona ~/", space_role: "home" };
    expect(homeSession(home)).toBe(true);
    expect(spaceLabel(home)).toBe(t("lib-terminals.my_terminals"));
    expect(spaceGroupLabel({ name: "Persona ~/", sessions: [home] })).toBe(t("lib-terminals.my_terminals"));
  });

  it("leaves every other space its host's name: herdr's own \"~\", an unknown role, an older hub", () => {
    for (const s of [{ space_name: "~" }, { space_name: "app", space_role: "future" }, { space_name: "Persona ~/" }]) {
      expect(homeSession(s)).toBe(false);
      expect(spaceLabel(s)).toBe(s.space_name);
      expect(spaceGroupLabel({ name: s.space_name, sessions: [s] })).toBe(s.space_name);
    }
    expect(spaceLabel({})).toBeUndefined();
  });
});
