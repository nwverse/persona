// The to-dos and the decision card a roundtable's result links to. The chair may suggest some; each one is linked only
// by the owner's click, and the server checks that it exists.
import { t } from "../../i18n";
import type { CollabResolution } from "../../lib/collab";
import { requestRoute } from "../../lib/card-focus";
import { interactionTitle } from "../../lib/inbox";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, IconButton } from "../../ui/atoms";

export interface CollabLinks {
  todo_ids: string[];
  decision_card_ref: string;
}

export function CollabResolutionLinks({ resolution, busy, readOnly, onSave }: {
  resolution: CollabResolution;
  busy: boolean;
  readOnly: boolean;
  onSave: (links: CollabLinks) => void;
}) {
  const todos = useStore((s) => s.todos);
  const cards = useStore((s) => s.interactions);
  const linked: CollabLinks = { todo_ids: resolution.linked_todo_ids ?? [], decision_card_ref: resolution.decision_card_ref ?? "" };
  const todoName = (id: string) => todos.find((x) => x.id === id)?.title || id;
  const cardOf = (id: string) => cards.find((x) => x.id === id);
  const cardName = (id: string) => {
    const card = cardOf(id);
    return card ? interactionTitle(card) : t("messages.collab_link_card");
  };
  const addTodo = (id: string) => onSave({ ...linked, todo_ids: [...linked.todo_ids, id] });
  const setCard = (id: string) => onSave({ ...linked, decision_card_ref: id });
  const suggestedTodos = (resolution.proposed_todo_ids ?? []).filter((id) => !linked.todo_ids.includes(id));
  const suggestedCard = resolution.proposed_card_ref && resolution.proposed_card_ref !== linked.decision_card_ref
    ? resolution.proposed_card_ref : "";
  const openTodos = todos.filter((x) => !x.done_at && !linked.todo_ids.includes(x.id));
  const openCards = cards.filter((x) => x.kind === "question" && !x.private && x.id !== linked.decision_card_ref);
  const none = linked.todo_ids.length === 0 && !linked.decision_card_ref;
  if (readOnly && none) return null;

  const row = (key: string, name: string, to: Route | undefined, remove: () => void) => (
    <span key={key} className="inline-flex min-w-0 items-center gap-1 rounded-control bg-field px-2 py-0.5 text-submeta text-ink">
      {to ? <a href={href(to)} onClick={(e) => onLinkClick(e, to, null)} className="truncate text-accent underline">{name}</a>
        : <span className="truncate">{name}</span>}
      {/* removes one link from the roundtable result; the to-do or card itself is untouched */}
      {!readOnly && <IconButton icon="x" size={22} iconSize={12} label={t("messages.collab_link_remove", { name })} disabled={busy} onClick={remove} />}
    </span>
  );
  const card = linked.decision_card_ref ? cardOf(linked.decision_card_ref) : undefined;
  return (
    <div data-testid="collab-links" role="group" aria-label={t("messages.collab_links")}
      className="flex w-full min-w-0 flex-wrap items-center gap-2 text-submeta text-ink-2">
      <span>{t("messages.collab_links")}</span>
      {linked.todo_ids.map((id) => row(id, todoName(id), { name: "todos", id },
        () => onSave({ ...linked, todo_ids: linked.todo_ids.filter((x) => x !== id) })))}
      {linked.decision_card_ref && row("card", cardName(linked.decision_card_ref), card && requestRoute(card), () => setCard(""))}
      {!readOnly && suggestedTodos.map((id) => (
        /* confirms the chair's suggested to-do link */
        <Button key={`s-${id}`} tone="secondary" size="sm" icon="plus" disabled={busy} onClick={() => addTodo(id)}>
          {t("messages.collab_link_suggested", { name: todoName(id) })}
        </Button>
      ))}
      {!readOnly && suggestedCard && (
        /* confirms the chair's suggested decision card link */
        <Button tone="secondary" size="sm" icon="plus" disabled={busy} onClick={() => setCard(suggestedCard)}>
          {t("messages.collab_link_suggested", { name: cardName(suggestedCard) })}
        </Button>
      )}
      {!readOnly && (openTodos.length > 0 || openCards.length > 0) && (
        /* links an open to-do or decision card the owner picks */
        <select
          value=""
          disabled={busy}
          aria-label={t("messages.collab_link_add")}
          className="h-8 min-w-0 max-w-full rounded-control bg-field px-2 text-submeta text-ink outline-none"
          onChange={(e) => {
            const [kind, id] = [e.target.value.slice(0, 1), e.target.value.slice(2)];
            if (kind === "t") addTodo(id);
            if (kind === "c") setCard(id);
          }}
        >
          <option value="">{t("messages.collab_link_add")}</option>
          {openTodos.length > 0 && (
            <optgroup label={t("messages.collab_link_todos")}>
              {openTodos.map((x) => <option key={x.id} value={`t:${x.id}`}>{x.title}</option>)}
            </optgroup>
          )}
          {openCards.length > 0 && (
            <optgroup label={t("messages.collab_link_cards")}>
              {openCards.map((x) => <option key={x.id} value={`c:${x.id}`}>{interactionTitle(x)}</option>)}
            </optgroup>
          )}
        </select>
      )}
    </div>
  );
}
