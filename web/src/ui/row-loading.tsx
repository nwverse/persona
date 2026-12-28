/** The fallback of a chat row's part that is still loading. It draws nothing, and says that something is coming: a row
 *  without a height that says so keeps its place (views/chat/virtual/VirtualTranscriptRows.tsx). */
export const rowLoading = <span hidden aria-busy="true" data-row-loading />;
