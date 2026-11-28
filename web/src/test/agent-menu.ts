import { act } from "react";
import { beforeAll } from "vitest";
import { t } from "../i18n";
import { agentMenuLayout } from "../views/AgentMenus";

// a single Agent's menu opens once its layout is in (views/AgentMenus.tsx agentMenuLayout, #18057): every file that
// opens one here has it in before its first test, so a click opens the menu at once
beforeAll(() => agentMenuLayout.load());

/** Expand More in an open single-Agent menu so its secondary commands can be exercised. */
export function openAgentMore() {
  const more = [...document.querySelectorAll<HTMLElement>('[role="menuitem"][aria-haspopup="menu"]')]
    .find((row) => row.textContent === t("sidebar.more"));
  if (!more) throw new Error("The Agent menu has no More submenu");
  act(() => more.click());
  return [...document.querySelectorAll<HTMLElement>('[role="menu"]')].at(-1)!;
}
