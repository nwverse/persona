import { lazy, Suspense, useEffect, useRef, useSyncExternalStore, type ReactNode } from "react";
import { t } from "../../i18n";
import { hasBoundConversation, type ExtensionConversation } from "../../lib/extension-conversation";
import { sessionTitle } from "../../lib/format";
import { getSession, useStore } from "../../lib/store";
import { Loading } from "../../ui/atoms";
import { PanelHeader } from "../../ui/PanelHeader";
import "./ExtensionConversationPanel.css";

const LazyChatView = lazy(() => import("./ChatView").then((m) => ({ default: m.ChatView })));

export interface ExtensionConversationChatProps {
  mid: string;
  sid: string;
  embedded: true;
  assistant: boolean;
  assistantManager: string;
}

export interface ExtensionConversationPanelProps {
  conversation: ExtensionConversation;
  onClose: () => void;
  /** Optional renderer for tests and controlled fixtures; defaults to native embedded ChatView. */
  renderChat?: (props: ExtensionConversationChatProps) => ReactNode;
}

export default function ExtensionConversationPanel({
  conversation,
  onClose,
  renderChat,
}: ExtensionConversationPanelProps) {
  const { draft, binding } = useSyncExternalStore(conversation.subscribe, conversation.getSnapshot);
  const bound = hasBoundConversation(binding) ? binding : null;
  const session = useStore(() => (bound ? getSession(bound.mid, bound.sid) : undefined));
  const rootRef = useRef<HTMLDivElement>(null);

  // Move keyboard focus into the panel shell on open when focus was blurred or remained behind a sheet,
  // without focusing a text input (which would unexpectedly raise a phone's soft keyboard).
  useEffect(() => {
    const aside = rootRef.current?.closest<HTMLElement>("[data-side-panel]");
    if (!aside) return;
    if (!aside.contains(document.activeElement)) {
      aside.focus({ preventScroll: true });
    }
  }, [conversation.key]);

  const context = conversation.getContext();
  const title = context?.title || bound?.title || (session ? sessionTitle(session) : "") || t("sidepanel.inbox_chat");
  const subtitle = context?.focus;

  return (
    <div
      ref={rootRef}
      className="ext-collab-panel"
      data-extension-conversation-panel=""
      data-binding-status={binding.status}
    >
      <div className="ext-collab-sheet-handle" aria-hidden="true">
        <span className="ext-collab-sheet-handle-bar" />
      </div>
      <PanelHeader icon="chat" title={title} subtitle={subtitle} onClose={onClose} />
      {bound ? (
        <div className="ext-collab-chat-host" data-extension-conversation-chat={`${bound.mid}/${bound.sid}`}>
          {renderChat ? (
            renderChat({
              mid: bound.mid,
              sid: bound.sid,
              embedded: true,
              assistant: session?.assistant ?? true,
              assistantManager: conversation.origin.manager,
            })
          ) : (
            <Suspense fallback={<div className="flex flex-1 items-center justify-center"><Loading /></div>}>
              <LazyChatView
                key={`${bound.mid}/${bound.sid}`}
                mid={bound.mid}
                sid={bound.sid}
                embedded
                assistant={session?.assistant ?? true}
                assistantManager={conversation.origin.manager}
              />
            </Suspense>
          )}
        </div>
      ) : (
        <>
          <div className="ext-collab-body p-4 text-meta text-ink-2">
            <p>{t("sidepanel.local_draft")}</p>
          </div>
          <div className="ext-collab-dock">
            <label className="ext-collab-composer">
              <span className="sr-only">{t("sidepanel.local_draft")}</span>
              <textarea
                className="ext-collab-textarea"
                rows={3}
                value={draft}
                onChange={(event) => conversation.setDraft(event.target.value)}
              />
            </label>
          </div>
        </>
      )}
    </div>
  );
}
