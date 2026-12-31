// Pure state machine behind PreviewPanel's one private-network confirmation flow and its pending navigation
// hand-off. Kept outside the React component so the authorization and navigation invariants can be model-tested:
// confirming a request is the only way allowed turns true, a stale confirm/dismiss callback cannot authorize or
// overwrite a newer decision, and a confirmed navigation stays pending until the reconnected stream delivers it once.

export type RemotePrivateNeed = { kind: "navigate"; url: string } | { kind: "reconnect" };
export type RemotePrivateConfirmRequest = { kind: "initial" } | RemotePrivateNeed;

export interface PreviewRemotePrivateState {
  allowed: boolean;
  confirm: RemotePrivateConfirmRequest | null;
  pendingNav: string | null;
}

export type PreviewRemotePrivateAction =
  | { type: "request"; request: RemotePrivateNeed }
  | { type: "confirm" }
  | { type: "dismiss" }
  | { type: "deliverPendingNav" };

export function initialPreviewRemotePrivateState(args: {
  remoteMode: boolean;
  classification: string | null;
  allowPrivateNetwork?: boolean;
}): PreviewRemotePrivateState {
  const allowed = args.allowPrivateNetwork === true;
  return {
    allowed,
    confirm: args.remoteMode && args.classification === "private" && !allowed ? { kind: "initial" } : null,
    pendingNav: null,
  };
}

function validNeed(request: RemotePrivateNeed): boolean {
  return request.kind === "reconnect" || request.url !== "";
}

export function reducePreviewRemotePrivateState(
  state: PreviewRemotePrivateState,
  action: PreviewRemotePrivateAction,
): PreviewRemotePrivateState {
  switch (action.type) {
    case "request": {
      const request = action.request;
      if (!validNeed(request) || state.allowed || state.confirm?.kind === "initial") return state;
      if (state.confirm === null) return { ...state, confirm: request };
      if (request.kind === "reconnect") return state;
      // A newer private navigation supersedes an earlier pending navigation or reconnect ask; duplicate requests
      // with the same target are a no-op.
      if (state.confirm.kind === "navigate" && state.confirm.url === request.url) return state;
      return { ...state, confirm: request };
    }
    case "dismiss":
      // The initial private literal gate has no dismiss; only a live navigate/reconnect request can be cancelled.
      if (state.confirm === null || state.confirm.kind === "initial") return state;
      return { ...state, confirm: null };
    case "confirm": {
      const request = state.confirm;
      if (request === null) return state;
      if (request.kind === "navigate") {
        return { allowed: true, confirm: null, pendingNav: request.url };
      }
      return { allowed: true, confirm: null, pendingNav: state.pendingNav };
    }
    case "deliverPendingNav":
      if (state.pendingNav === null) return state;
      return { ...state, pendingNav: null };
  }
}
