# Sidebar chats

The Persona sidebar's chats, top to bottom: directions, pinned chats, conversation groups, Waiting for you and Recent.
One table for every client, so the order and the groups of the same chats cannot drift apart (#25987). All chats, ids
and tags are made up.

Replayed by:

- web: `web/src/views/sidebar-chats.fixture.test.ts` (`personaChatOrder`);
- iPhone and iPad: `apple/PersonaTests/SidebarChatsFixtureTests.swift` (`AssistantSidebarGroups`, `ConversationGroups`).

`cases.json` is `{schema_version: 1, operation: "sidebar_chats", cases: [...]}`. A case has a `name`, a `description` of
the rule it holds, and:

- `input.assistant`: the fields of `GET /api/v1/assistant` the order reads; `input.conversations`: the session rows.
- `input.running` / `input.needs_you`: the chats with work running, or something waiting on the owner, under them in the
  direction tree.
- `input.recent_limit`: the placement limit of Recent; five when absent, `0` lists every chat.
- `expected`: the session ids of `directions`, `pinned`, `waiting` and `recent`, and `groups` as `{tag, color, chats}` in
  the list's order, empty ones included.

Not here, because the clients differ on purpose: how many waiting, running and unread chats show before a row folds the
rest (twelve on the web, five on the iPhone, #28606), and the web's per-browser sorting by minute, hour or day.

A changed rule changes `expected` and both clients in one pull request. Add a case for a new rule instead of a test in one
client only.
