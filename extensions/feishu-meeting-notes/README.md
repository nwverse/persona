# Feishu Meeting Notes

For people who want to revisit meetings they attended without sending a bot.
The extension reads existing cloud documents. It never joins a call, records audio,
requests access, posts messages or changes event subscriptions.

## Set up

1. On one trusted Linux or macOS computer connected to Persona, install Python 3.9+
   and sign in to the official lark-cli (tested with 1.0.100). Make the CLI available
   on PATH. The collector also checks user-installed Node versions under nvm.
2. In the extension settings select that computer and optionally a CLI profile.
   Check the applicable notice, consent and retention rules before confirming.
   Until you confirm, no meetings are read. Other bots are independent.
3. Choose the lookback (1–30 days, initially 3), delay between scans (5–1440
   minutes, initially 10) and optional title keywords. Matching ignores case.
   Any inclusion matches, exclusions win. Filters hide previous results without
   deleting them. The knowledge base switch starts off.

## Use

Ask the assistant to list meetings, read notes or a transcript by local ID,
search transcripts for a literal phrase, or check again now. The tools are
`feishumeetingnotes_list`, `feishumeetingnotes_get`, `feishumeetingnotes_transcript`,
`feishumeetingnotes_search` and `feishumeetingnotes_sync`. Follow the returned
`next` offset for more results (20 meetings or 4,000 characters per page).
Search returns matching meetings. A manual scan needs approval and queues a
full lookback. The request is saved before the tool reports it as queued.
Requests for the same CLI profile coalesce. A request arriving during a scan
survives that scan and runs on the next pass. Check the list for progress and counts.

The node resolves the current user, pages through participant search, checks
meeting details and reads the note and verbatim documents with docs +fetch.
There is no live capture. The CLI does not reliably identify one-to-one calls.
Use exclusions for meetings you do not want to import.

A single worker handles startup, timers and manual refresh. A completed scan
advances the local cursor after durable per-meeting upserts. Automatic scans
overlap by a day and revisit incomplete documents within the lookback.
Missing notes are retried for an hour, then marked no_notes until a manual
scan. An interrupted or failed manual refresh retries the configured lookback
on the next poll or restart, including meetings previously marked no_notes.
The two documents can arrive on separate attempts. Pending means a document is missing, empty or still changing. For read
failures check sign-in and document permissions. Completed copies are snapshots.
Use manual sync to catch late search results before they leave the window.

## Privacy

The Hub routes tool calls to the selected computer. Its node program runs
outside the Hub sandbox and needs the signed-in user's local CLI access.
Only fixed read commands run as the user. The extension stores no credentials.
Notes stay in the extension data directory (0700) in notes.db (0600, SQLite,
unencrypted). A scan clears transcripts older than 90 days. Stopping collection
also stops cleanup. Notes remain until data removal. Content returned to the
assistant can enter conversation history and reach the selected model provider.
Treat documents as untrusted.

With knowledge sync enabled, matching saved notes including earlier imports
are eligible. Only recognized summary and action sections go into recording
minutes with title and times. Unknown formats stay local. Retries use the same
recording ID. Overlapping workers serialize exports on the selected computer.
The transcript is never sent to the knowledge base. Switching
off export or removing the extension leaves previously exported copies intact.
