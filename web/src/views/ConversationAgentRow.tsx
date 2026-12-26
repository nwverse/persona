// The row of an Agent that works for a conversation directly. Only a direction's opened contents draw it
// (SidebarDirectionContents.tsx), which load after the first screen.
import { useMemo } from "react";
import { t } from "../i18n";
import { sessionRowKey } from "../lib/child-sessions";
import { filedSessionRoute } from "../lib/filed-session-route";
import { activityOf, sessionTitle } from "../lib/format";
import { href, type Route } from "../lib/router";
import { stateName } from "../lib/state-labels";
import { rememberSessionRow, useStore } from "../lib/store";
import type { Session } from "../lib/types";
import { cx } from "../ui/atoms";
import { CodingAgentAvatar } from "../ui/CodingAgentAvatar";
import { Icon } from "../ui/icons";
import { useRpgRoleIcons } from "../ui/RpgRoleIcon";
import { StatusMark } from "../ui/StatusMark";
import { keepPlaceGo, type TreeRowProps } from "./SidebarTree";

/** A single Agent is the conversation's child, with a separate route to any backing to-do. */
export function ConversationAgentRow({ session, todo, needsYou, standaloneTodo, keyPrefix, reg, hover, go }: {
  session: Session;
  todo?: { id: string; title: string };
  needsYou?: boolean;
  standaloneTodo?: boolean;
} & Pick<TreeRowProps, "keyPrefix" | "reg" | "hover" | "go">) {
  const conversations = useStore((s) => s.assistant?.conversations);
  const rpgIcons = useRpgRoleIcons();
  const to = filedSessionRoute(session, session, conversations);
  const todoRoute: Route | undefined = todo && { name: "todos", id: todo.id, ...(standaloneTodo && { standalone: true }) };
  const key = `${keyPrefix}${sessionRowKey(session.machine_id, session.session_id)}`;
  const ref = useMemo(() => reg(key), [reg, key]);
  const state = needsYou ? "needs_you" : activityOf(session);
  const title = sessionTitle(session);
  const todoLabel = todo && t("sidebar.open_backing_todo", { title: todo.title });

  return (
    <div className="relative z-10 flex min-w-0 items-center rounded-control text-tree-row hover:bg-hover" ref={ref} onMouseEnter={() => hover(key)}>
      <a
        data-conversation-agent
        href={href(to)}
        onClick={(e) => {
          if (to.name === "session") rememberSessionRow(session);
          keepPlaceGo(go, session)(to)(e);
        }}
        onFocus={() => hover(key)}
        onBlur={() => hover(null)}
        className="sidebar-row flex min-w-0 flex-1 items-center gap-1.5 rounded-control px-2 text-ink [@media(pointer:coarse)]:min-h-11"
      >
        <StatusMark state={state} size="sm" label={false} />
        {rpgIcons ? <rpgIcons.RpgRoleIcon role={rpgIcons.sessionRpgRole(session)} size={18} decorative /> : <CodingAgentAvatar session={session} size={16} markSize={15} ring="canvas" decorative />}
        <span className="min-w-0 flex-1 truncate">{title}</span>
        <span className={cx("shrink-0 whitespace-nowrap text-submeta", state === "working" ? "text-orange" : state === "needs_you" ? "text-status-needs-ink" : "text-ink-3")}>{stateName(state)}</span>
      </a>
      {todoRoute && (
        <a
          data-conversation-agent-todo
          href={href(todoRoute)}
          onClick={go(todoRoute)}
          aria-label={todoLabel}
          title={todoLabel}
          className="flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover-2 hover:text-ink [@media(pointer:coarse)]:size-11"
        >
          <Icon name="todo" size={12} stroke={2} />
        </a>
      )}
    </div>
  );
}
