package persona.feature.assistant

import persona.core.contracts.Session

/**
 * Neutral conversation history helpers shared by domain spaces and the Health space (#41744, #13500).
 * Keeps archived chats and side chats out of space histories, newest first (`updated_at`; ties by `sessionId`).
 */
internal object SpaceHistory {
    /** Lists open non-side conversations for a space, newest first (`updated_at`; ties by `sessionId` ascending). */
    fun conversations(conversations: List<Session>): List<Session> = conversations
        .filter { !it.archived && !it.isSideChat }
        .distinctBy { it.key }
        .sortedWith(compareByDescending<Session> { it.updated }.thenBy { it.sessionId })
}
