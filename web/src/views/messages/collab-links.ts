// What a roundtable's result links to, and what the owner may change about it. The chair's suggestions are choices like
// any other: only the owner's pick links something, and the server checks that it exists.
import { t } from "../../i18n";
import type { CollabResolution } from "../../lib/collab";
import { interactionTitle } from "../../lib/inbox";
import type { Todo } from "../../lib/todos";
import type { Interaction } from "../../lib/types";

export interface CollabLinks {
  todo_ids: string[];
  decision_card_ref: string;
}

export interface CollabLinkChoice {
  key: string;
  label: string;
  /** The links after this choice. */
  links: CollabLinks;
}

export function collabLinks(resolution: CollabResolution, todos: readonly Todo[], cards: readonly Interaction[]): {
  names: string[];
  choices: CollabLinkChoice[];
} {
  const now: CollabLinks = { todo_ids: resolution.linked_todo_ids ?? [], decision_card_ref: resolution.decision_card_ref ?? "" };
  const todoName = (id: string) => todos.find((x) => x.id === id)?.title || id;
  const cardName = (id: string) => {
    const card = cards.find((x) => x.id === id);
    return card ? interactionTitle(card) : t("messages.collab_link_card");
  };
  const suggested = (resolution.proposed_todo_ids ?? []).filter((id) => !now.todo_ids.includes(id));
  const suggestedCard = resolution.proposed_card_ref !== now.decision_card_ref ? resolution.proposed_card_ref ?? "" : "";
  const withTodo = (id: string): CollabLinks => ({ ...now, todo_ids: [...now.todo_ids, id] });
  const withCard = (id: string): CollabLinks => ({ ...now, decision_card_ref: id });
  const choices: CollabLinkChoice[] = [
    ...suggested.map((id) => ({ key: `todo:${id}`, label: t("messages.collab_link_suggested", { name: todoName(id) }), links: withTodo(id) })),
    ...(suggestedCard ? [{ key: `card:${suggestedCard}`, label: t("messages.collab_link_suggested", { name: cardName(suggestedCard) }), links: withCard(suggestedCard) }] : []),
    ...now.todo_ids.map((id) => ({ key: `drop:${id}`, label: t("messages.collab_link_remove", { name: todoName(id) }),
      links: { ...now, todo_ids: now.todo_ids.filter((x) => x !== id) } })),
    ...(now.decision_card_ref ? [{ key: "drop-card", label: t("messages.collab_link_remove", { name: cardName(now.decision_card_ref) }), links: withCard("") }] : []),
    ...todos.filter((x) => !x.done_at && !now.todo_ids.includes(x.id) && !suggested.includes(x.id))
      .map((x) => ({ key: `todo:${x.id}`, label: t("messages.collab_link_todo", { name: x.title }), links: withTodo(x.id) })),
    ...cards.filter((x) => x.kind === "question" && !x.private && x.id !== now.decision_card_ref && x.id !== suggestedCard)
      .map((x) => ({ key: `card:${x.id}`, label: t("messages.collab_link_question", { name: interactionTitle(x) }), links: withCard(x.id) })),
  ];
  return { names: [...now.todo_ids.map(todoName), ...(now.decision_card_ref ? [cardName(now.decision_card_ref)] : [])], choices };
}
