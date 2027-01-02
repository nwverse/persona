import Foundation
import PersonaCoreC

/// Pure projections need no core handle. They run synchronously on their caller, so a client must keep sizable
/// projections off the main actor; none of these functions performs file IO or creates a worker.
public enum PersonaCoreProjections {
    public static func sort(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_sort)
    }

    public static func answer(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_answer)
    }

    /// Unlike the other inputs, this is a bare JSON string containing the option label.
    public static func displayAnswer(optionLabelJSON: String) throws -> String {
        try project(optionLabelJSON, using: persona_core_display_answer)
    }

    public static func streamChunks(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_stream_chunks)
    }

    public static func turns(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_turns)
    }

    public static func taskIndex(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_task_index)
    }

    public static func viewedImages(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_viewed_images)
    }

    /// Projects one complete Agents snapshot into ordered rows, badge_rows, badge and header. `bot_homes` is the
    /// counted Home Chat subset and is omitted when zero.
    public static func needsYou(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_needs_you)
    }

    /// Projects one sidebar snapshot into `{directions, pinned, groups, waiting, recent}`.
    public static func sidebarChats(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_sidebar_chats)
    }

    /// Searches one caller-timed session snapshot and returns an ordered JSON array of
    /// `{machine_id, session_id, score}`, including `[]` for no hits.
    public static func sessionSearch(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_session_search)
    }

    /// Projects one hub item into `{fields: [[group, text], ...], index: string | null}`.
    public static func chatSearch(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_chat_search)
    }

    /// Projects one `{operation, input}` request for an Inbox snapshot or section-bar trace.
    public static func inbox(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_inbox)
    }

    /// Projects one caller-timed Assistant entries snapshot into the shared rows, platform lists, activity and tray.
    public static func entries(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_entries)
    }

    /// Projects one `{operation, input}` request: triage (section, rule, last), groups (rows and counts) or related
    /// (ordered keys).
    public static func triage(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_triage)
    }

    /// Projects one pending card record into `{card_class, actions}` without executing any action. No card returns `{}`.
    public static func cardActions(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_card_actions)
    }

    /// Projects one settled background round `{items, display?}` into `{folds, lock?, marked?}`.
    public static func backgroundFold(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_background_fold)
    }

    /// Replays one side-session snapshot into `{fold, rows, cards}`.
    public static func sideFold(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_side_fold)
    }

    /// Projects one `{operation, ...}` deep-link request: build `{path}`, links `{web, app}` or parse
    /// `{page, reason?, route?}`. A refused URL returns a result object, not an error.
    public static func deepLinks(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_deep_links)
    }

    /// Projects one `{operation, input}` rewind request (`eligibility`, `rewind_points` or `branch_view`) without
    /// executing any rewind.
    public static func rewindEdit(inputJSON: String) throws -> String {
        try project(inputJSON, using: persona_core_project_rewind_edit)
    }

    private static func project(
        _ input: String,
        using projection: (UnsafePointer<UInt8>?, Int) -> PersonaCoreBytes
    ) throws -> String {
        let input = Array(input.utf8)
        return try input.withUnsafeBufferPointer { buffer in
            let output = projection(buffer.baseAddress, buffer.count)
            // The C contract transfers every returned allocation to its caller, including an empty failure result.
            defer { persona_core_bytes_free(output) }
            guard let pointer = output.data else { throw PersonaCoreProjectionError.emptyResult }
            let data = Data(bytes: pointer, count: output.length)
            guard let result = String(data: data, encoding: .utf8) else {
                throw PersonaCoreProjectionError.invalidUTF8Result
            }
            return result
        }
    }
}

public enum PersonaCoreProjectionError: Error, Equatable {
    case emptyResult
    case invalidUTF8Result
}
