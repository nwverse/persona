import Foundation

/// The new-conversation page's call (docs/assistant/voice.md 6.14, #31254): where there is no conversation to bind yet (a
/// new conversation, or the main page before there is a main conversation), the composer's phone icon opens the
/// conversation for the call and calls it there, so the call, its captions and what it hands over end up in a
/// conversation listed like any other. The page owns the conversation's start (its picks, the main flag, the durable
/// start, the failure card); the call's side (the voice module, `PersonaCalls`) owns "Calling…" and the call.
struct StarterCall {
    /// The hub whose voice extension takes the call (the hub-level group the Persona page shows).
    let group: String
    /// Opens the conversation as a typed first message opens it, with the page's picks but an empty first message, and
    /// lists it at once; its key. Throws the start's failure (the page's failure card already shows a coded one).
    let open: @MainActor () async throws -> SessionKey
    /// Moves the page to the conversation once the call goes ahead in it (not after the owner hung up meanwhile).
    let show: @MainActor (SessionKey) -> Void

    /// The call-first start on `api` with the page's picks (`choice`, built as for a typed first message): its session.
    /// On a hub with `assistant_start_ops` it carries `op` and is retried as a typed start is (`AssistantStart`).
    static func start(api: APIClient, choice: FailedStart.Choice, receipts: Bool, op: UUID = UUID()) async throws -> Session {
        try await AssistantStart.run(receipts: receipts, op: op) { op in
            try await api.openConversation(launcher: choice.launcher, model: choice.model, permissionMode: choice.permissionMode,
                                           effort: choice.effort, main: choice.main, opID: op)
        }
    }
}

extension APIClient {
    /// A call-first start (docs/assistant/voice.md 6.14): `POST /api/v1/assistant/conversations` with an empty first
    /// message and no images, so nothing goes to the model and the conversation starts idle; the call bound to it hands
    /// it its first message. Otherwise the request a typed start sends: the page's picks, `main` on the main page before
    /// there is a main conversation, and the start's op id. Typed starts keep `startConversation`.
    func openConversation(launcher: String? = nil, model: String? = nil, permissionMode: String? = nil, effort: String? = nil,
                          main: Bool = false, opID: UUID? = nil) async throws -> Session {
        try await startConversation(prompt: "", launcher: launcher, model: model, permissionMode: permissionMode, effort: effort,
                                    main: main, opID: opID)
    }
}
