// Opt-in Labs (#33014): compact single-row top switcher bar for Agent sessions with subagents.
// Lazy-loaded only when the browser-local `subagent_switcher` lab is on (0 B on first screen when off).
import { useMemo } from "react";
import { t } from "../../i18n";
import { useStore } from "../../lib/store";
import type { TaskIndex } from "../../lib/tasks";
import type { Interaction, Item, Machine, Session, StatusMarkState, Subagent } from "../../lib/types";
import { cx, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import {
  collectOverviewSubagents,
  groupOverviewSubagents,
  type OverviewSubagentItem,
  type OverviewSubagentStatus,
} from "./overview-subagents";

const MAX_VISIBLE_TABS = 3;

export interface SubagentTabBarProps {
  session: Session;
  subagents?: readonly Subagent[];
  children: readonly Session[];
  items: readonly Item[];
  tasks: TaskIndex;
  activeSubagent?: { mid: string; sid: string };
  onSelectMain: () => void;
  onSelectSubagent: (item: OverviewSubagentItem) => void;
  /** Optional explicit overrides for unit tests / controlled previews. */
  allSessions?: readonly Session[];
  interactions?: readonly Interaction[];
  machines?: Machine[];
}

function statusMarkState(status: OverviewSubagentStatus): StatusMarkState | undefined {
  if (status === "needs_you") return "needs_you";
  if (status === "running") return "working";
  return undefined;
}

function StatusDot({ status }: { status: OverviewSubagentStatus }) {
  const mark = statusMarkState(status);
  if (mark) return <StatusMark state={mark} size="sm" />;
  if (status === "failed") {
    return <span aria-hidden className="h-1.5 w-1.5 shrink-0 rounded-full bg-red" />;
  }
  return <span aria-hidden className="h-1.5 w-1.5 shrink-0 rounded-full bg-ink-3/50" />;
}

function statusLabel(status: OverviewSubagentStatus): string {
  if (status === "needs_you") return t("chat-sessionoverview.status_needs_you");
  if (status === "running") return t("chat-subagentcard.status_running");
  if (status === "failed") return t("chat-sessionoverview.status_failed");
  return t("chat-sessionoverview.ended");
}

function SubagentTabBarInner({
  session,
  subagents,
  children,
  items,
  tasks,
  activeSubagent,
  onSelectMain,
  onSelectSubagent,
  allSessions,
  interactions,
  machines,
}: SubagentTabBarProps & {
  allSessions: readonly Session[];
  interactions: readonly Interaction[];
  machines: Machine[];
}) {
  const menu = useMenu();
  const mergedSession = useMemo(
    () => (subagents !== undefined && subagents !== session.subagents ? { ...session, subagents: [...subagents] } : session),
    [session, subagents],
  );
  const ordered = useMemo(() => {
    const unified = collectOverviewSubagents({
      session: mergedSession,
      children,
      allSessions,
      interactions,
      items,
      tasks,
      machines,
    });
    const { running, ended } = groupOverviewSubagents(unified);
    return [...running.map((r) => r.item), ...ended.map((r) => r.item)];
  }, [mergedSession, children, allSessions, interactions, items, tasks, machines]);

  if (ordered.length === 0) return null;

  const isActive = (it: OverviewSubagentItem) =>
    Boolean(activeSubagent && activeSubagent.mid === it.mid && activeSubagent.sid === it.sid);

  let visible = ordered.slice(0, MAX_VISIBLE_TABS);
  let overflow = ordered.slice(MAX_VISIBLE_TABS);
  if (activeSubagent && overflow.length > 0) {
    const idx = overflow.findIndex(isActive);
    if (idx >= 0) {
      const promoted = overflow[idx];
      const demoted = visible[visible.length - 1];
      visible = [...visible.slice(0, -1), promoted];
      overflow = [demoted, ...overflow.slice(0, idx), ...overflow.slice(idx + 1)];
    }
  }

  const mainActive = !activeSubagent || !ordered.some(isActive);
  const overflowNeeds = overflow.some((it) => it.status === "needs_you");
  const overflowRunning = overflow.some((it) => it.status === "running");

  const overflowItems: MenuItem[] = menu.anchor
    ? overflow.map((it) => {
        const current = isActive(it);
        return {
          key: it.key,
          label: it.title,
          hint: it.provenance || statusLabel(it.status),
          state: statusMarkState(it.status),
          checked: current,
          radio: true,
          current,
          onSelect: () => onSelectSubagent(it),
        };
      })
    : [];

  return (
    <nav
      aria-label={t("chat-sessionoverview.subagent_switcher_nav")}
      data-subagent-tab-bar
      className="flex h-8 min-h-8 shrink-0 items-center gap-1 overflow-hidden border-b border-line bg-page px-2 text-submeta"
    >
      <button
        type="button"
        data-subagent-tab="main"
        aria-pressed={mainActive}
        onClick={onSelectMain}
        className={cx(
          "flex h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-chip border px-2 transition-colors",
          mainActive
            ? "border-line bg-surface font-medium text-ink"
            : "border-transparent bg-field text-ink-2 hover:bg-hover hover:text-ink",
        )}
      >
        <span>{t("chat-sessionoverview.subagent_switcher_main")}</span>
      </button>

      <div className="flex min-w-0 flex-1 items-center gap-1 overflow-hidden">
        {visible.map((it) => {
          const active = isActive(it);
          return (
            <button
              key={it.key}
              type="button"
              data-subagent-tab={it.id}
              data-subagent-status={it.status}
              aria-pressed={active}
              title={it.provenance ? `${it.title} · ${it.provenance}` : it.title}
              onClick={() => onSelectSubagent(it)}
              className={cx(
                "flex h-6 min-w-0 max-w-44 items-center gap-1.5 rounded-chip border px-2 transition-colors",
                active
                  ? "border-accent bg-surface font-medium text-ink"
                  : "border-transparent bg-field text-ink-2 hover:bg-hover hover:text-ink",
              )}
            >
              <StatusDot status={it.status} />
              <span className="min-w-0 truncate">{it.title}</span>
            </button>
          );
        })}
      </div>

      {overflow.length > 0 && (
        <button
          type="button"
          data-subagent-overflow
          aria-haspopup="menu"
          aria-expanded={Boolean(menu.anchor)}
          aria-label={t("chat-sessionoverview.subagent_switcher_more_aria", { count: overflow.length })}
          onClick={menu.open}
          className="flex h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-chip bg-field px-2 font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          {(overflowNeeds || overflowRunning) && (
            <StatusMark state={overflowNeeds ? "needs_you" : "working"} size="sm" />
          )}
          <span>{t("chat-sessionoverview.subagent_switcher_more", { count: overflow.length })}</span>
          <Icon name="chevron" size={11} />
        </button>
      )}

      {menu.anchor && overflow.length > 0 && (
        <Menu anchor={menu.anchor} items={overflowItems} onClose={menu.close} align="right" width={320} />
      )}
    </nav>
  );
}

const EMPTY_SESSIONS: readonly Session[] = [];
const EMPTY_INTERACTIONS: readonly Interaction[] = [];
const EMPTY_MACHINES: Machine[] = [];

export function SubagentTabBar(props: SubagentTabBarProps) {
  const sessionsByMachine = useStore((s) => (props.allSessions ? undefined : s.sessions));
  const storeSessions = useMemo(
    () => (sessionsByMachine ? Object.values(sessionsByMachine).flat() : EMPTY_SESSIONS),
    [sessionsByMachine],
  );
  const storeInteractions = useStore((s) => (props.interactions ? undefined : s.interactions));
  const storeMachines = useStore((s) => (props.machines ? undefined : s.machines));
  return (
    <SubagentTabBarInner
      {...props}
      allSessions={props.allSessions ?? storeSessions}
      interactions={props.interactions ?? storeInteractions ?? EMPTY_INTERACTIONS}
      machines={props.machines ?? storeMachines ?? EMPTY_MACHINES}
    />
  );
}
