import type { ReactNode } from "react";
import { t } from "../../i18n";
import { shortPath } from "../../lib/format";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";

/** A chip after the prompts that runs something instead of filling the box (Health's report upload). */
export interface StarterAction {
  key: string;
  icon: IconName;
  label: string;
  onClick: () => void;
  disabled?: boolean;
  testId?: string;
}

export interface ChatEmptyStateProps {
  assistant?: boolean;
  personaName?: string;
  cwd?: string;
  canCompose?: boolean;
  onPick: (prompt: string) => void;
  /** A page's own starter in the chat's shape (Health, #36574): its icon and the icon's color, its title, line and
   *  prompts in place of the chat's. Left out, the chat's own are drawn. */
  icon?: IconName;
  iconColor?: string;
  title?: string;
  subtitle?: string;
  starters?: readonly string[];
  actions?: readonly StarterAction[];
  /** Drawn under the chips: a page's source line, or a read that failed with its Retry. */
  children?: ReactNode;
  /** In a page's own flow (Health's home): no vertical centring or padding of its own. */
  inline?: boolean;
  testId?: string;
}

export function ChatEmptyState({
  assistant,
  personaName,
  cwd,
  canCompose,
  onPick,
  icon,
  iconColor,
  title: ownTitle,
  subtitle: ownSubtitle,
  starters: ownStarters,
  actions = [],
  children,
  inline,
  testId,
}: ChatEmptyStateProps) {
  const title = ownTitle ?? (assistant
    ? t("chat-emptystate.ask_persona", { name: personaName?.trim() || "Persona" })
    : t("chat-emptystate.new_chat"));
  const shortenedCwd = ownSubtitle === undefined && !assistant && cwd ? shortPath(cwd) : "";
  const subtitle = ownSubtitle ?? (shortenedCwd || t("chat-emptystate.subtitle"));
  const starters = ownStarters ?? (assistant
    ? [
        t("chat-emptystate.assistant_starter_todos"),
        t("chat-emptystate.assistant_starter_messages"),
        t("chat-emptystate.assistant_starter_tasks"),
      ]
    : [
        t("chat-emptystate.agent_starter_repo"),
        t("chat-emptystate.agent_starter_git"),
        t("chat-emptystate.agent_starter_tests"),
      ]);
  const chip = "max-w-full rounded-full border border-line bg-surface px-3 py-1.5 text-xs text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink text-balance cursor-pointer disabled:cursor-default disabled:opacity-60";

  return (
    <div className={inline ? "flex flex-col items-center text-center" : "my-auto flex flex-col items-center justify-center py-14 text-center"} data-testid={testId}>
      <div className="size-10 rounded-[12px] bg-inset border border-line flex items-center justify-center text-ink-2 mb-3" style={iconColor ? { color: iconColor } : undefined}>
        <Icon name={icon ?? (assistant ? "sparkles" : "chat")} size={18} />
      </div>
      <h2 className="text-[length:var(--chat-body)] font-semibold text-ink">{title}</h2>
      <p
        className={`text-xs text-ink-3 mt-1 max-w-[440px] ${shortenedCwd ? "font-mono truncate" : ""}`}
        title={shortenedCwd ? cwd : undefined}
      >
        {subtitle}
      </p>
      {canCompose && (
        <div className="flex flex-wrap justify-center gap-2 mt-5 max-w-[520px]">
          {starters.map((prompt) => (
            <button key={prompt} type="button" onClick={() => onPick(prompt)} className={chip}>
              {prompt}
            </button>
          ))}
          {actions.map((a) => (
            <button key={a.key} type="button" onClick={a.onClick} disabled={a.disabled} data-testid={a.testId} className={cx(chip, "inline-flex items-center gap-1.5")}>
              <Icon name={a.icon} size={13} className="shrink-0" style={iconColor ? { color: iconColor } : undefined} />
              {a.label}
            </button>
          ))}
        </div>
      )}
      {children}
    </div>
  );
}
