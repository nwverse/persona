// Adapt the normalized fixture fields to HarmonyOS's existing TypeScript readers. No
// native hooks, expected values or eligibility rules belong in this adapter.
import { evaluateRewindEligibility, projectBranchView } from '../../entry/src/main/ets/core/RewindEdit.ts';
import { evaluateRewindPoint } from '../../entry/src/main/ets/core/RewindPoints.ts';

export function harmonyRewindEdit({ operation, input }) {
  if (operation === 'branch_view') {
    const { visible_items, visible_feed, partial, ...view } = projectBranchView(input);
    return view;
  }
  const { session: s, item: it, viewer_role } = input;
  const caps = s.capabilities;
  const session = {
    sessionId: s.session_id, assistant: s.assistant, assistantKind: s.assistant_kind,
    agent: s.agent ?? '', sourceKind: s.source_kind ?? null, driver: s.driver,
    isSubagent: s.is_subagent ?? false, guest: s.guest ?? false, archived: s.archived ?? false,
    readOnly: s.read_only ?? false, state: s.state ?? 'idle', starting: s.starting ?? false,
    pendingInteractions: s.pending_interactions ?? 0, hasQueuedMessages: s.has_queued_messages ?? false,
    hasPendingInput: s.has_pending_input ?? false, switching: s.switching ?? false, localSending: s.local_sending ?? false,
    capabilities: caps ? {
      read: caps.read, send: caps.send, rewind: caps.rewind, rewindCode: caps.rewind_code,
      editInPlace: caps.edit_in_place, rewindAnyPoint: caps.rewind_any_point,
    } : null,
  };
  const item = {
    id: it.id, role: it.role, kind: it.kind, text: it.text ?? '', hasImages: it.has_images ?? false,
    imageOnly: it.image_only ?? false, queued: it.queued ?? false, wake: it.wake ?? false,
    from: it.from ?? '', injected: it.injected ?? false, sourceKind: it.source_kind ?? '',
    beforeCompact: it.before_compact ?? false, retiredSegment: it.retired_segment ?? false,
    withdrawn: it.withdrawn ?? false,
  };
  if (operation === 'eligibility') {
    const e = evaluateRewindEligibility(viewer_role, session, item);
    return {
      show_edit_action: e.showEditAction, action_label: e.actionLabel, can_edit_in_place: e.canEditInPlace,
      can_rewind: e.canRewind, can_rewind_code: e.canRewindCode, block_reason: e.blockReason, confirm_notice: e.confirmNotice,
    };
  }
  if (operation === 'rewind_points') {
    const p = evaluateRewindPoint(viewer_role, session, item, s.can_fork === true);
    return {
      can_rewind: p.canRewind, needs_stop: p.needsStop, block_reason: p.blockReason,
      alternative: p.alternative, restores_text: p.restoresText,
    };
  }
  throw new Error('unexpected rewind operation');
}
