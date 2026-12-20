export interface CallReturnPillVisibilityInput {
  readonly hasProfile: boolean;
  readonly overlayVisible: boolean;
  readonly voiceActive: boolean;
  readonly viewingActiveVoiceChat: boolean;
  readonly hasMinimizedCall: boolean;
  readonly remoteLiveCallCount: number;
  readonly starterCallPhase: string;
}

export function isCallReturnPillVisible(input: CallReturnPillVisibilityInput): boolean {
  if (!input.hasProfile || input.overlayVisible) return false;
  const starterOpening = (input.starterCallPhase === 'opening' || input.starterCallPhase === 'still_opening' || input.starterCallPhase === 'binding') && !input.voiceActive;
  return (input.voiceActive && !input.viewingActiveVoiceChat) || input.hasMinimizedCall || input.remoteLiveCallCount > 0 || starterOpening;
}

export function computeCallReturnPillTopPadding(
  isWide: boolean,
  isDemo: boolean,
  compactNavInset: number
): number {
  if (isWide) return isDemo ? 54 : 12;
  return isDemo ? Math.max(58, compactNavInset + 56) : Math.max(52, compactNavInset + 50);
}

export function computeActiveRecordingBannerTopPadding(
  callPillVisible: boolean,
  isWide: boolean,
  isDemo: boolean,
  defaultTopVp: number = 4
): number {
  if (!callPillVisible) return defaultTopVp;
  return isWide ? (isDemo ? 62 : 60) : (isDemo ? 64 : 56);
}
