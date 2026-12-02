// A secret run's and a secret hand-off's cards (lib/tool-detail.ts isSecretRun / isSecretHandoff): drawn only for such a
// permission, so they load with the first one (Interactions.tsx InteractionCard, behind PermissionCardFrame), off the
// first screen (#20767).
// What the agent is waiting on (questions, plans, permissions, terminal dialogs, MCP forms and links), as Beautiful UI's Approval Card.
import { useLayoutEffect, useRef, useState } from "react";
import type { Interaction } from "../../lib/types";
import { secretHandoffInput, secretRunInput } from "../../lib/tool-detail";
import { Button, SECRET_INPUT } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { useChatCardTapGuard } from "./card-tap-guard";
import { Card, CODE_BOX, resolve, useCardKeys } from "./Interactions";

export function SecretRunCard({ ix }: { ix: Interaction }) {
  const [busy, setBusy] = useState<"run" | "decline" | null>(null);
  const [password, setPassword] = useState("");
  const input = useRef<HTMLInputElement>(null);
  const keys = useCardKeys();
  const tapGuard = useChatCardTapGuard(ix);
  // a field taken off the page keeps its value until collected, and Firefox offers to save a formless password field
  // that is removed while it holds one (its form-removal capture): it is emptied before React removes it
  useLayoutEffect(() => {
    const el = input.current;
    return () => {
      if (el) el.value = "";
    };
  }, []);
  const { machine, purpose, delivery, commands } = secretRunInput(ix.tool_input);
  // without commands in tool_input the hub's summary (the computer, the purpose and every command) stands in for them;
  // with neither, nothing says what would run and Run stays off
  const summary = commands.length ? "" : (ix.summary?.trim() ?? "");
  // the hub refuses a password of spaces alone
  const ready = password.trim() !== "" && (commands.length > 0 || summary !== "");
  const label = ix.fields?.find((f) => f.key === "password")?.label?.trim() || t("chat-interactions.password");
  const send = async (body: Record<string, unknown>, key: "run" | "decline") => {
    setPassword("");
    setBusy(key);
    await resolve(ix, body, { handoffCard: true });
    setBusy(null);
  };
  return (
    <Card
      kicker={t("chat-interactions.secret_run_kicker")}
      title={t("chat-interactions.secret_run_title", { machine })}
      cardKeys={keys}
      tapGuard={tapGuard}
      footer={
        <>
          <Button tone="quiet" busy={busy === "decline"} disabled={busy !== null} onClick={() => void send({ allow: false }, "decline")}>
            {t("chat-interactions.secret_run_decline")}
          </Button>
          <Button tone="primary" busy={busy === "run"} disabled={busy !== null || !ready} onClick={() => void send({ allow: true, values: { password } }, "run")}>
            {t("chat-interactions.secret_run_run")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-2">
        {purpose && <p className="text-[13px] leading-relaxed whitespace-pre-wrap text-ink">{purpose}</p>}
        {commands.length > 0 ? (
          <div>
            <div className="mb-1 text-[11px] font-medium text-ink-3">{t("chat-interactions.secret_run_commands")}</div>
            {/* one block per command: a long one that wraps never reads as two */}
            <div className="flex flex-col gap-1.5">
              {commands.map((c, i) => <pre key={i} data-secret-run-command className={CODE_BOX}>{c}</pre>)}
            </div>
          </div>
        ) : (
          summary && <pre data-secret-run-summary className={CODE_BOX}>{summary}</pre>
        )}
        {delivery === "env" && (
          <p role="alert" className="flex items-start gap-1.5 text-xs leading-snug font-medium text-orange">
            <Icon name="warning" size={13} className="mt-px shrink-0" />
            {t("chat-interactions.secret_run_env_warning")}
          </p>
        )}
        <div className="flex flex-col gap-1">
          {/* The user's computer password, not this site's: "one-time-code" keeps Chrome from offering to save it (its
              password parser skips such fields) and from suggesting a generated one ("new-password" would); no name, no
              form. */}
          <input
            ref={input}
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            // Enter only puts the keyboard away, as Return does on the iPhone card
            onKeyDown={(e) => {
              if (e.key !== "Enter") return;
              e.preventDefault();
              e.currentTarget.blur();
            }}
            placeholder={label}
            aria-label={label}
            disabled={busy !== null}
            {...SECRET_INPUT}
            autoComplete="one-time-code"
            autoCapitalize="off"
            autoCorrect="off"
            enterKeyHint="done"
            className="h-8 w-full min-w-0 rounded-control bg-surface px-2.5 text-[13px] text-ink shadow-btn outline-none placeholder:text-ink-3"
          />
          <span className="text-[12px] leading-snug text-ink-3">{t("chat-interactions.secret_run_note")}</span>
        </div>
      </div>
    </Card>
  );
}

/**
 * The hand-off card (#3962): secret values a provider holds, handed to one Agent run once the user approves here. Only
 * this card approves it (lib/card-answer.ts sends its approval with the card's feature; Overview's rows and the
 * notifications open the chat instead), and no key does: Allow is a press of its button. It says what goes where:
 * each variable with the item it comes from, the Agent and its computer, where it runs and what it is asked.
 */
export function SecretHandoffCard({ ix }: { ix: Interaction }) {
  const [busy, setBusy] = useState<"allow" | "always" | "deny" | null>(null);
  const keys = useCardKeys();
  const tapGuard = useChatCardTapGuard(ix);
  const { variables, store, agent, machine, cwd, prompt } = secretHandoffInput(ix.tool_input);
  // nothing says what would be handed over: only Deny
  const ready = variables.length > 0;
  const go = async (body: Record<string, unknown>, key: "allow" | "always" | "deny") => {
    setBusy(key);
    await resolve(ix, body, { handoffCard: true });
    setBusy(null);
  };
  const lead = agent
    ? t("chat-interactions.secret_handoff_lead", { agent, machine })
    : t("chat-interactions.secret_handoff_lead_unnamed", { machine });
  return (
    <Card
      kicker={t("chat-interactions.permission_kicker")}
      title={store ? ix.tool_title || ix.summary || t("chat-interactions.secret_handoff_title") : t("chat-interactions.secret_handoff_title")}
      cardKeys={keys}
      tapGuard={tapGuard}
      footer={
        <>
          <Button tone="quiet" busy={busy === "deny"} disabled={busy !== null} onClick={() => void go({ allow: false }, "deny")}>
            {t("chat-interactions.deny")}
          </Button>
          <span className="flex gap-1.5">
            {ix.always_label && (
              <Button tone="secondary" busy={busy === "always"} disabled={busy !== null || !ready} onClick={() => void go({ allow: true, always: true }, "always")}>
                {t("chat-interactions.always_allow")}
              </Button>
            )}
            <Button tone="primary" busy={busy === "allow"} disabled={busy !== null || !ready} onClick={() => void go({ allow: true }, "allow")}>
              {t("chat-interactions.allow")}
            </Button>
          </span>
        </>
      }
    >
      <div className="flex flex-col gap-2">
        <p className="text-[13px] leading-relaxed text-ink">{store ? ix.summary : machine ? lead : t("chat-interactions.secret_handoff_lead_bare")}</p>
        <ul className="flex flex-col gap-1">
          {variables.map((v) => (
            <li key={v.name} data-handoff-variable className="flex min-w-0 items-baseline gap-2">
              <code className="shrink-0 font-mono text-[12px] text-ink">{v.name}</code>
              <span className="min-w-0 break-words text-[13px] text-ink-2">{v.title ? `${v.provider} › ${v.title}` : v.provider}</span>
            </li>
          ))}
        </ul>
        {(cwd || prompt) && (
          <div className="flex flex-col gap-0.5 text-[12px] leading-snug text-ink-3">
            {cwd && <span data-handoff-cwd className="truncate font-mono">{cwd}</span>}
            {prompt && <span data-handoff-prompt className="line-clamp-2">{prompt}</span>}
          </div>
        )}
        <span className="text-[12px] leading-snug text-ink-3">
          {t("chat-interactions.secret_handoff_note")}
          {ix.always_label ? ` ${t("chat-interactions.secret_handoff_always_scope", { scope: ix.always_label })}` : ""}
        </span>
      </div>
    </Card>
  );
}
