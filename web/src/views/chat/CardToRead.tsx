// A request only another app takes the answer to (`answer_in`, #41220): what it asks as text to read, with every choice
// and the whole plan or command, one line on where to answer it, and Stop, which still works from here. Nothing in it
// answers, so nothing is greyed out and its Details open. Off the first screen: Interactions.tsx loads it (lazyPage) with
// the first such card, its strings (`chat-cardblocked`) in the rest of the catalog.
import { useState } from "react";
import { t } from "../../i18n";
import { cardToRead } from "../../lib/answer-target";
import { errorText } from "../../lib/api";
import { sessionCan } from "../../lib/format";
import { getSession, useStore } from "../../lib/store";
import { cardToolName } from "../../lib/turns";
import type { Interaction } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { CardText } from "./CardDetails";
import { Card } from "./Interactions";
import { PermissionBody } from "./PermissionCard";

export function CardToRead({ ix }: { ix: Interaction }) {
  const canStop = useStore((s) => s.conn !== "offline" && sessionCan(getSession(ix.machine_id, ix.session_id), "interrupt"));
  const [stopping, setStopping] = useState(false);
  const stop = async () => {
    setStopping(true);
    try {
      const { interruptAgent } = await import("../../lib/interrupt-agent");
      await interruptAgent(ix.machine_id, ix.session_id);
      toast(t("chat-chatview.interrupted"));
    } catch (e) {
      toast(t("chat-chatview.interrupt_failed", { error: errorText(e) }), "error");
    } finally {
      setStopping(false);
    }
  };
  const plan = ix.kind === "plan";
  const permission = ix.kind === "permission";
  const choices = (ix.questions ?? []).flatMap((q) => q.options ?? []);
  return (
    <Card
      kicker={t(plan ? "chat-interactions.plan_kicker" : permission ? "chat-interactions.permission_kicker" : "chat-interactions.question")}
      title={plan ? t("chat-interactions.plan_title")
        : permission ? t("chat-delegate.supervisor_held_permission", { tool: cardToolName(ix) || ix.tool_name || "" })
        : (ix.questions ?? []).map((q) => q.question).join("\n\n")}
      footer={
        <>
          <p data-card-to-read={cardToRead(ix)} role="status" className="flex min-w-0 flex-1 basis-56 items-start gap-1.5 text-label leading-snug text-ink-2">
            <Icon name="monitor" size={13} stroke={2.2} className="mt-px shrink-0 text-ink-3" />
            <span className="min-w-0 [overflow-wrap:anywhere]">{t("chat-cardblocked.orca")}</span>
          </p>
          {canStop && (
            <Button size="sm" className="touch-hit shrink-0" busy={stopping} disabled={stopping} onClick={() => void stop()}>
              {t("chat-cardblocked.stop")}
            </Button>
          )}
        </>
      }
    >
      {plan && <CardText id={`${ix.id}:plan`} title={t("chat-interactions.plan_title")} text={ix.plan ?? ""} look="markdown" lines={6}
        className="rounded-control bg-inset px-3 py-2.5 shadow-hairline" />}
      {permission && <PermissionBody ix={ix} />}
      {choices.length > 0 && (
        <ul className="flex min-w-0 list-disc flex-col gap-1 pl-4 text-meta leading-snug text-ink">
          {choices.map((o) => (
            <li key={o.label} className="[overflow-wrap:anywhere]">
              {o.label}
              {o.description && <span className="text-ink-2"> — {o.description}</span>}
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
