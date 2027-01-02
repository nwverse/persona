import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { bindBranchViewCore, clearBranchViewCore } from './BranchViewProjection.ts';
import { projectRewindEditOrFallback } from './CoreProjections.ts';
import type { EditActionLabel, RewindBlockReason, RewindConfirmNotice, RewindEligibility, RewindEligibilityItem,
  RewindEligibilitySession, ViewerRole } from './RewindEdit.ts';
import type { RewindPointAlternative, RewindPointBlockReason, RewindPointEligibility } from './RewindPoints.ts';

const edits = new BackgroundProjection(8);
const points = new BackgroundProjection(8);

export function bindRewindEditCore(worker: ProjectionWorker | undefined): void {
  edits.bind(worker);
  points.bind(worker);
  bindBranchViewCore(worker);
}

export function clearRewindEditCore(): void {
  edits.clear();
  points.clear();
  clearBranchViewCore();
}

interface CandidateCapabilities {
  send?: boolean;
  rewind?: boolean | null;
  rewind_code?: boolean | null;
  edit_in_place?: boolean;
  rewind_any_point?: boolean;
}

interface CandidateSession {
  session_id: string;
  assistant: boolean;
  agent: string;
  source_kind?: string | null;
  is_subagent: boolean;
  guest: boolean;
  archived: boolean;
  read_only: boolean;
  state: string;
  starting: boolean;
  pending_interactions: number;
  has_queued_messages: boolean;
  has_pending_input: boolean;
  switching: boolean;
  local_sending: boolean;
  capabilities?: CandidateCapabilities;
  can_fork: boolean;
}

interface CandidateItem {
  id: string;
  role: string;
  kind: string;
  text?: string;
  has_images: boolean;
  image_only: boolean;
  queued: boolean;
  wake: boolean;
  from: string;
  injected: boolean;
  source_kind: string;
  before_compact: boolean;
  retired_segment: boolean;
  withdrawn?: boolean;
}

interface Candidate {
  viewer_role: ViewerRole;
  session: CandidateSession;
  item: CandidateItem;
}

function candidate(operation: 'eligibility' | 'rewind_points', role: ViewerRole, s: RewindEligibilitySession,
  item: RewindEligibilityItem, canFork: boolean): string {
  const c = s.capabilities;
  // Without an explicit capability the TS driver descriptor can override the legacy terminal rule.
  // Never key a descriptor-dependent decision by launcher name alone.
  if (s.driver && (c?.rewind === undefined || c.rewind === null)) return '';
  for (const field of [s.sessionId, s.agent, s.sourceKind ?? '', s.state, item.id, item.kind, item.role, item.from, item.sourceKind]) {
    if (typeof field !== 'string' || field.length > 512 || /[\ud800-\udfff]/u.test(field)) return '';
  }
  if (!s.sessionId.trim() || !item.id.trim() || !Number.isSafeInteger(s.pendingInteractions) ||
    s.pendingInteractions < 0 || s.pendingInteractions > 4294967295) return '';
  const caps: CandidateCapabilities | undefined = c ? { send: c.send, rewind: c.rewind, rewind_code: c.rewindCode,
    edit_in_place: c.editInPlace, rewind_any_point: c.rewindAnyPoint } : undefined;
  const session: CandidateSession = {
    session_id: s.sessionId, assistant: s.assistant, agent: s.agent, source_kind: s.sourceKind,
    is_subagent: s.isSubagent, guest: s.guest, archived: s.archived, read_only: s.readOnly, state: s.state,
    starting: s.starting, pending_interactions: s.pendingInteractions, has_queued_messages: s.hasQueuedMessages,
    has_pending_input: s.hasPendingInput, switching: s.switching, local_sending: s.localSending, capabilities: caps, can_fork: canFork
  };
  const message: CandidateItem = {
    id: item.id, role: item.role, kind: item.kind, has_images: item.hasImages, image_only: item.imageOnly,
    queued: item.queued, wake: item.wake, from: item.from, injected: item.injected, source_kind: item.sourceKind,
    before_compact: item.beforeCompact, retired_segment: item.retiredSegment, withdrawn: item.withdrawn
  };
  if (operation === 'rewind_points' && c?.rewindAnyPoint === true) {
    if (typeof item.text !== 'string' || item.text.length > 8192 || /[\ud800-\udfff]/u.test(item.text)) return '';
    message.text = item.text;
  }
  const input: Candidate = { viewer_role: role, session, item: message };
  const request: Record<string, Object> = { 'operation': operation, 'input': input };
  return JSON.stringify(request);
}

interface EditDecision {
  show_edit_action: boolean;
  action_label: EditActionLabel;
  can_edit_in_place: boolean;
  can_rewind: boolean;
  can_rewind_code: boolean;
  block_reason: RewindBlockReason | null;
  confirm_notice: RewindConfirmNotice | null;
}

interface PointDecision {
  can_rewind: boolean;
  needs_stop: boolean;
  block_reason: RewindPointBlockReason | null;
  alternative: RewindPointAlternative | null;
  restores_text: boolean;
}

// Admission requires byte-for-byte equality to the complete, typed cold decision. Decode afresh so
// no caller can mutate another read. The two operations have separate keys and in-flight limits.
function editResult(raw: string): RewindEligibility | undefined {
  const r = JSON.parse(raw) as EditDecision;
  if (typeof r.show_edit_action !== 'boolean' || typeof r.can_edit_in_place !== 'boolean' ||
    typeof r.can_rewind !== 'boolean' || typeof r.can_rewind_code !== 'boolean') return undefined;
  return { showEditAction: r.show_edit_action, actionLabel: r.action_label, canEditInPlace: r.can_edit_in_place,
    canRewind: r.can_rewind, canRewindCode: r.can_rewind_code, blockReason: r.block_reason, confirmNotice: r.confirm_notice };
}

function pointResult(raw: string): RewindPointEligibility | undefined {
  const r = JSON.parse(raw) as PointDecision;
  if (typeof r.can_rewind !== 'boolean' || typeof r.needs_stop !== 'boolean' || typeof r.restores_text !== 'boolean') return undefined;
  return { canRewind: r.can_rewind, needsStop: r.needs_stop, blockReason: r.block_reason,
    alternative: r.alternative, restoresText: r.restores_text };
}

export function projectedEdit(role: ViewerRole, session: RewindEligibilitySession, item: RewindEligibilityItem,
  pureTS: (viewer: ViewerRole, s: RewindEligibilitySession, row: RewindEligibilityItem) => RewindEligibility): RewindEligibility {
  const request = edits.enabled ? candidate('eligibility', role, session, item, false) : '';
  if (!request) return pureTS(role, session, item);
  return projectRewindEditOrFallback(request, editResult, (): RewindEligibility => {
    const e = pureTS(role, session, item);
    if (edits.canSubmit) {
      const expected: EditDecision = { show_edit_action: e.showEditAction, action_label: e.actionLabel, can_edit_in_place: e.canEditInPlace,
        can_rewind: e.canRewind, can_rewind_code: e.canRewindCode, block_reason: e.blockReason, confirm_notice: e.confirmNotice };
      edits.read(request, JSON.stringify(expected));
    }
    return e;
  }, edits);
}

export function projectedRewindPoint(role: ViewerRole, session: RewindEligibilitySession, item: RewindEligibilityItem,
  canFork: boolean, pureTS: (viewer: ViewerRole, s: RewindEligibilitySession, row: RewindEligibilityItem,
    fork: boolean) => RewindPointEligibility): RewindPointEligibility {
  const request = points.enabled ? candidate('rewind_points', role, session, item, canFork) : '';
  if (!request) return pureTS(role, session, item, canFork);
  return projectRewindEditOrFallback(request, pointResult, (): RewindPointEligibility => {
    const p = pureTS(role, session, item, canFork);
    if (points.canSubmit) {
      const expected: PointDecision = { can_rewind: p.canRewind, needs_stop: p.needsStop, block_reason: p.blockReason,
        alternative: p.alternative, restores_text: p.restoresText };
      points.read(request, JSON.stringify(expected));
    }
    return p;
  }, points);
}
