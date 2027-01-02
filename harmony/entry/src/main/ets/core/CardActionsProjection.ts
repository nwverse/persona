import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { DecisionCardActions, DecisionCardInput, ReplyDraftCardActions } from './CardActions.ts';

const cards = new BackgroundProjection(4);

export function bindCardActionsCore(worker: ProjectionWorker | undefined): void { cards.bind(worker); }
export function clearCardActionsCore(): void { cards.clear(); }

// The export builds new offers from facts. It cannot interpret a server override, an unknown
// field, a direction target or a device restriction. Never hand it the declared card as facts.
function standardPair(card: Object | null | undefined, kind: string, disabled: boolean): boolean {
  if (card == null) return true;
  if (typeof card !== 'object' || Array.isArray(card)) return false;
  const row = card as Record<string, Object>;
  if (row['card_class'] !== kind || Object.keys(row).some(key => key !== 'card_class' && key !== 'actions')) return false;
  const actions = row['actions'];
  if (!Array.isArray(actions) || actions.length !== 2) return false;
  for (let i = 0; i < 2; i++) {
    const entry = actions[i] as Record<string, Object>;
    if (!entry || typeof entry !== 'object' || Array.isArray(entry) || entry['key'] !== (i === 0 ? 'later' : 'dismiss') ||
      entry['disabled'] !== (i === 1 && disabled ? true : undefined) || entry['target'] !== undefined ||
      Object.keys(entry).some(key => key !== 'key' && key !== 'disabled')) return false;
  }
  return true;
}

interface PairAction {
  key: string;
  disabled?: boolean;
}

interface ActionPair {
  card_class: string;
  actions: PairAction[];
}

// The complete cold result, including action order, must match before either flag can be reused.
function admit(input: string, kind: string, local: ReplyDraftCardActions): void {
  if (!cards.canSubmit || local.later?.disabled !== false || !local.dismiss) return;
  const dismiss: PairAction = local.dismiss.disabled ? { key: 'dismiss', disabled: true } : { key: 'dismiss' };
  const expected: ActionPair = { card_class: kind, actions: [{ key: 'later' }, dismiss] };
  cards.read(input, JSON.stringify(expected));
}

function pair(raw: string): ReplyDraftCardActions {
  const card = JSON.parse(raw) as ActionPair;
  return { later: { disabled: card.actions[0].disabled === true }, dismiss: { disabled: card.actions[1].disabled === true } };
}

export function projectedReplyDraftActions(card: Object | null | undefined,
  pureTS: () => ReplyDraftCardActions): ReplyDraftCardActions {
  if (!cards.enabled || !standardPair(card, 'confirm_send', false)) return pureTS();
  const input = '{"shape":"reply_draft"}';
  const hit = cards.cached(input);
  if (hit) return pair(hit);
  const local = pureTS();
  admit(input, 'confirm_send', local);
  return local;
}

// A persisted blocked decision offers only Later and Dismiss, independent of options and review.
// The projection knows neither the chosen answer nor a local recorded refusal. Keep the round
// check on the client and never send, cache or recover a choice from the returned actions.
export function projectedDecisionActions(input: DecisionCardInput, blocked: boolean,
  pureTS: () => DecisionCardActions): DecisionCardActions {
  if (!cards.enabled || input.card == null || input.blockerRecorded || input.blockerChoice || input.isWithoutAsk || input.isVerification ||
    input.done || input.expired || input.inTray !== true || input.offeredBefore === false) return pureTS();
  let request: string;
  if (blocked) {
    if (input.delivery !== 'blocked' || !projectionText(input.chosen, 4096) || !input.chosen.trim() ||
      !standardPair(input.card, 'answer', false)) return pureTS();
    request = '{"shape":"decision","facts":{"ask":{"outcome":"decide","delivery":"blocked"}},"expired":false}';
  } else {
    // Without two options or a review the only other exact pair has a disabled Dismiss. Require
    // the declared answer class: a verification or a conclusion must not be inferred to be a decision.
    if (input.hasOptions !== false || input.hasDecisionReview !== false || input.delivery ||
      input.chosen || input.dismissalId || input.sameRoundDismissed || !standardPair(input.card, 'answer', true)) return pureTS();
    request = '{"shape":"decision","facts":{"ask":{"outcome":"decide"}},"expired":false}';
  }
  const hit = cards.cached(request);
  if (hit) {
    const actions = pair(hit);
    return { later: actions.later, dismiss: actions.dismiss, askInMain: undefined, askInDirection: undefined,
      askInDirectionTarget: undefined, writeOther: undefined, isBlockedRound: blocked };
  }
  const local = pureTS();
  if (local.isBlockedRound === blocked && !local.askInMain && !local.askInDirection && !local.askInDirectionTarget && !local.writeOther) {
    admit(request, 'answer', local);
  }
  return local;
}
