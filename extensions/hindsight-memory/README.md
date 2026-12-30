# Hindsight Memory

Hindsight Memory connects Persona to a self-managed [Hindsight](https://github.com/hindsightai/hindsight) service. The adapter is an opt-in memory source. It uses the Go extension runtime and Hindsight's HTTP API (verified against 1.3.3).

## Reverting cross-day consolidation

After 0.1.22 writes its ledger, keep the same package and switch on `document_only_observations` to revert the grouping policy. Older binaries discard generation and scope information when saving. Pause new submissions, drain outstanding receipts and intents, and take a matched backup of the ledger and provider before switching. Keep the endpoint, identity, grants and checkpoints unchanged. Verify the active setting, a single-document write and the visibility of its parents before resuming. The switch does not undo provider history or reprocess earlier documents. To resume grouping across days, follow the same procedure and switch the option off. Writes made in single-document mode retain their document boundary until replaced by a new revision.

## Configuration

Install the extension and configure it in the host settings form.

- **Endpoint** is the service origin. HTTPS and numeric loopback HTTP are supported. An empty endpoint leaves the extension disabled.
- **Enable memory processing** explicitly permits queries and processing at that endpoint. The host must also grant the configured network destination. The access check uses the authenticated bank list without writing data.
- **API key** is a host-managed secret. It is passed only as a bearer header to the configured origin. Supply it when the service requires authentication.
- **Owner namespace** is an opaque, stable installation-specific identifier. Choose a distinct value for each owner. The bank prefix defaults to `persona` and the legacy dataset defaults to `default`.
- **Enable experimental writes** permits the host-only mutation RPCs. It defaults to off. For automatic archive delivery, the Persona manager must pin this installation as the primary writer, set `write: true`, grant the main archive space (`""`) and `private` write visibility, and use the same `owner_id` as the extension.
- **Limit observations to one document** (`document_only_observations`, off by default) limits new consolidation to individual documents and filters multi-document observations on read. Existing document permissions, epoch fences and verified receipts still apply.
- **Filter irrelevant memories** (`recall_rerank_prune`, on by default) asks a configured decision model to prune unhelpful hits. Without reranking, scored hits require a positive keyword score or a literal match for the full query of at least two characters. Older responses without scores retain their original order and eligibility.
- **Minimum recall score** (`recall_min_score`, optional) sets the inclusive Hindsight `min_scores.final` floor. Leave it unset unless you have measured your model. A high floor can discard relevant memories.
- **Operation timeout** bounds each operation attempt (120 seconds by default). A timed-out write has a pending receipt and can be resumed. Interactive `memory.entries` reads have a separate 2.5 s adapter ceiling; the host may impose a shorter deadline.

Use dedicated banks and one authorized writer per dataset. The bank ID is derived from the configured prefix and the owner, space and dataset coordinates. Scope and visibility are separate strict tag filters inside each bank. The privileged host must supply coordinates from its authenticated scene and data-processing grant. Unrelated service records, untagged records, and observations without verifiable source lineage are excluded from the adapter's recall.

## Original sources

For operators of a private primary writer, `raw_sources_only` defaults to false. Upgrade the manager and extension together, keep the same ledger and grants, and check the conversation strategy below. Enabling this setting automatically includes the owner's main, direction and ordinary conversations on the Assistant computer, including new ones. No session list is needed. Use comma-separated project slugs in `raw_excluded_projects` to opt out. An empty list includes every eligible project. The main conversation and unbound conversations remain private. Project bindings narrow applicability and never grant workers access to conversation text.

The writer uses original chat days from `raw_connector`, complete documents, direct owner choices and explicit memories. The collecting extension must permit copying and export. The manager requests one pending document at a time, at most once per minute. A rejected, incomplete or unsupported response stays pending until its source revision changes. It never substitutes a title or a link. Conversations use a stable document per binding and replace the verified transcript after 30 quiet minutes. The host skips active sessions and refuses oversized input (1 MiB) instead of silently truncating it.

1. Set `raw_since` to the first UTC date to include (YYYY-MM-DD). Leave it empty to skip historical replay. Enter a conservative estimated price in US cents per MiB in `raw_cents_per_mib`. Leave `raw_daily_cents` at zero and enable `raw_sources_only` to preview history. Live writes can continue during preview.
2. Read the manager log entries for `original source estimate` and `original conversation estimate`. Estimates cover available inputs. Newly available bodies are priced separately. A zero rate gives counts only. Each historical attempt reserves the estimated cost rounded up to a whole cent. For example, 100 documents of 8 KiB each at 100 cents per MiB reserve 100 cents.
3. Set a positive daily allowance to authorize historical replay. The shared estimate resets at midnight UTC. Uncertain attempts keep their reservation. A document that costs more than the entire allowance waits for a higher allowance. This bounds estimated input costs. Provider billing, consolidation and live updates may cost more.

During catch-up, projects keep their previous summaries until eligible original material has completed delivery. Projects without replacement material can keep their fallback. Imported rule copies are hidden. Turning `raw_sources_only` off restores the existing summary and `conversation_sources` behavior without deleting documents or resetting receipts.

## Conversation history trial

This advanced option is for operators who want Hindsight to extract facts from owner conversations. An empty `conversation_sources` setting keeps the trial off. Upgrade the manager and update the existing extension installation in place to 0.1.24. Keep its ledger, endpoint, dataset and owner grant. The manager needs a private primary writer and query sharing. An older extension does not advertise the experimental source capability.

Before opting in, verify that the existing bank has a strategy named `conversation` with `retain_extraction_mode` set to `concise` and `retain_chunk_size` set to 12000. Set its retain mission to preserve the subject, speaker, answer time and final conclusion, treating earlier conflicting choices as history. The adapter reads the configuration and leaves a batch pending if the strategy is missing or incompatible. It never patches the bank.

Set `conversation_sources` to `<project-slug>=<logical-session-id>` in the extension settings. Separate multiple pairs with commas. Each direction must still be active and bound to the selected project. Main has no reliable project boundary. Add `~=<main-session-id>` separately only if the entire main history is appropriate for this bank. Never use that entry for a project-only pilot.

The project comes from the direction record, or from the conversation's own project when the record has none. It must equal the configured slug. If both are set and disagree, the conversation is not eligible for either project. History starts at the latest of the direction start, the record's project change and the conversation's project change. Rebinding therefore keeps earlier text out of the new project, including after switching back. Text not yet sent when the binding changes is not sent later. A binding saved without a change time uses the direction start.

A selection replaces ordinary sources only while its conversation has an eligible binding and reaches the engine. It takes over after its first confirmed document. If a read keeps failing or a batch stays unconfirmed for 30 minutes, the ordinary sources return until the conversation is delivered again, and documents already delivered stay in recall. Without an eligible binding, the project's group, person and topic summaries and timeline keep being sent and recalled, and its conversation documents leave recall. Before each recall the manager checks every selected conversation with one read for each kind of record, so the cost does not grow with the selection. It keeps none of those answers for the next recall. The delivery state comes from memory, and until the lane has read it after a restart or a purge, the summaries stay. A check over 20 ms is logged. The manager logs each change of state and each failure with the session ID, the step and an error class, without content. Summary events skipped while a conversation replaced them are not replayed when it stops, so that summary returns to the engine at its next update.

A conversation that has collected sensitive categories, or whose categories are not known yet, is read only if the owner trusts this extension as their own or granted it those categories. Otherwise it counts as ineligible and the log says `sensitive_not_granted`. Turns are still screened one by one before sending.

Known limitation: conversation text from before the binding is not sent, while summaries covering that period still leave recall once the conversation is delivered. A project bound late can lose older context until the selection is cleared.

The first scan includes available history since that start, or all available main history. For supported device questions and task decisions, the record includes the question, selected text, server acceptance time and matter. A task decision needs the current matching round and an unsuperseded owner card record. Owner-only knowledge qualifies. Money and in-person decisions, delegated answers, private forms, missing receipts and incomplete previews are excluded. Server acceptance time may differ from the physical tap.

An owner turn runs from the owner's words to the next input that starts a turn. Tool results, their attachments and task notices that did not wake the assistant continue it, and their content is not sent. A supervision message, wake, schedule or message from another conversation ends it. Words typed while the assistant works are included. A stored message that lost its send ID is accepted only when an owner receipt has exactly the same words within two minutes. Words or replies that the privacy or credential screen flags are left out.

When an upgrade changes which lines are chosen, the manager delivers the history again on its own. It groups the lines already sent, confirms each resulting operation with the adapter, then overwrites those documents in place with a higher revision. If a document cannot be confirmed, nothing is overwritten and the log says `step=previous_documents`. Do not clear the checkpoint, because the old document would then stay beside the new ones.

The background lane groups turns into immutable documents under one conversation source. It closes a document before the next turn would exceed 12,000 characters, or after 30 quiet minutes when the session is idle (the same `chatRetainWindow` as ordinary chat batches). Actions use one line and have no message quota. A single oversized turn can span documents. Each line carries a UTC timestamp. The manager resumes from a logical cursor and stores fingerprints and operation receipts without copying transcript text into settings. If staged text disappears, the manager checks the original operation before regrouping. A pending or unreachable provider delays progress. Changing history can require local rescanning. A completed batch does not need another extraction. The idle deadline is measured from the newest unsent line that qualifies for memory. Supervision messages, tool output and other excluded items do not extend it. It is evaluated at lane time, so a restart or segment switch rechecks it from the durable cursor without losing unseen turns.

A failed or cancelled extraction waits 5 minutes, then 30 minutes, 2 hours and 6 hours between later attempts. The failure count and next retry time are stored with the cursor, so a restart does not shorten the wait. The batch stays queued, the cursor does not pass it, and later text in that conversation waits with it. A completed batch resets the count.

Known limitation: while a knowledge base write holds the metadata lock, the current project summary check returns nothing instead of waiting. That one recall can omit the selected project's current summary. The next recall checks again.

While a selection is eligible, the manager excludes group, person and topic summaries linked to its project, including indivisible summaries shared with other projects. Summaries linked only to unrelated projects remain eligible. Selecting main also excludes unassigned summaries. Raw chat archive messages and the current project summary remain eligible. The adapter checks current summary and decision hashes to exclude project timeline entries and older decisions, including observation parents. An edited project summary keeps its last delivered version in recall until the adapter has read the new text back. Clearing the summary, withdrawing it or making the project unshareable hides it at once. Free-form corrections across documents depend on provider extraction.

A read-only replay of 1,140 rows produced 18 backfill documents averaging 10,828 characters after deduplication. Keeping all rows gave 18 averaging 10,885. Simulating the live idle rule per logical session, a flush before each new user turn after at least 30 quiet minutes gave 33 documents averaging 5,937 characters (all 33 contained user text); the same replay with the old two-minute window gave 108 documents averaging 1,814 characters. The replay lacks live working status and polling times.

One UTC+8 day in this transcript contained 64,981 characters and produced 9 live documents at the 30-minute window (average 7,220 characters, all with user text), versus 34 documents averaging 1,911 characters with the old two-minute window. Two earlier 7,788-character extractions cost USD 0.0437 and 0.0470. Scaling by characters gives USD 0.36–0.39 for the single transcript day and USD 1.20–1.29 for a separate five-conversation day of about 213,000 characters; the total character count is unchanged by the idle window.

For a live budget example, assume 1,000 fixed input tokens per document at USD 2 per million input tokens. Adjusting for the fixed overhead already included in the 7,788-character samples adds about USD 0.05 for 34 documents, so the 9-document day adds roughly USD 0.01–0.02 and costs about USD 0.38–0.41. Applying the observed 34-to-9 document reduction (about 0.26) to the five-conversation pause density gives roughly 29 documents and about USD 1.24–1.33 per day instead of USD 1.36–1.46 at two minutes. Actual pauses, prompt size, output length and caching can change this estimate. Consolidation, retries and initial history are extra. No paid extraction ran during this replay.

While catching up, the lane checks active sources every three seconds for up to 90 seconds per background round, and the lane itself ticks about once a minute. With one source, 18 backfill documents would take roughly 5–13 minutes if the provider takes 10–30 seconds per document and local reads are fast. Slow pages, competing sources or provider failures extend that time.

To roll back, clear `conversation_sources` on the same installation. Normal summary routing resumes and trial conversations leave recall. This does not delete provider documents, undo accepted requests or replay summary events skipped during the trial. Re-enabling can process unseen history from the disabled period. Keep the upgraded package until pending writes are settled.

## Process protocol

Version `0.1.19` gives this source the globally unique contribution ID `hindsight-memory`. Installations pinned to the earlier `memory` ID need an explicit binding update when upgrading. Keep the same owner, dataset and bank prefix to preserve access to existing data. The RPC namespace remains `memory`.

The manifest uses the `memory_sources` contribution with implicit `memory.entries` and the optional `retain` method for archive delivery. Every semantic read requires a nonempty query. The query-less pool refresh returns an empty page, with a dataset acknowledgement when the host requested v2.

For legacy requests without a string scope, a query addressed to the main space (`space` empty or `"main"`) is an authorized main-space read in either wire shape the trusted host sends: the published v1 scene frame built from the authenticated conversation, or the private v2 envelope (`contract_version: 2` plus the configured `dataset_id`, acknowledged in the answer). With no project it recalls the `global/main` pool; with bound projects it merges `global/main` with each matching project scope. A v2 dataset that does not match the configured dataset is denied. A non-main privacy space keeps the explicit-project boundary and never widens to `global/main` (it is a separate bank partition, and candidate lineage re-checks the exact scope). Plain v1 frames are only accepted because the extension runs behind the trusted host's process RPC; every result still passes the strict scope/visibility tag filters and the local document-lineage check, so a provider returning out-of-scope records cannot leak them. An unsupported domain/layer yields no entries. Pages are bounded and their cursors check that the result has not changed.

Recall defaults to the `mid` budget and 4,096 tokens, including the same limit for source facts. One entries read recalls up to 500 candidates and returns them in pages of at most `limit` (1–500) entries and 96 KiB. Later pages reuse the first page's provider answer. It is held in memory for at most 10 seconds, only for the cursor of that read, and every page checks it again against the current ledger and grant. V1 pages contain only original facts. V2 pages also carry observations marked with `observation: true`. The adapter checks every parent against the current ledger and requires a common scope and visibility. The host must recheck every ID in `source_refs` before using an observation. The compatibility field `source_ref` contains only the first ID.

Version `0.1.18` separates project membership from topic labels. The trusted host derives the following v2 fields from the authenticated scene. Each returned entry repeats its labels alongside the legacy `origin_space` and applicability fields.

| Field | Storage and read behavior |
| --- | --- |
| `space` | Empty and `main` select the same bank. Each other space selects its own bank under the configured owner and dataset. Conflicting `space_id` or audience coordinates are rejected. |
| `project` | Optional Persona project slug, stored as `persona-project:<digest>`. Owners requesting a project see only that project. Shared reads also admit uncategorized global shares without a project. Unbound shared reads default to global shares. |
| `all_shared_projects` | Optional boolean for v2 `memory.entries`. True requires main space, worker scope, shared visibility, no owner hint and no project or topic filters. It includes shared project and global records in one recall. The adapter checks each parent, binds the grant into the cursor and echoes true on every page. The initialization method advertises support. Older hosts omit this field and a new host queries an older adapter with the original scope directly. |
| `topic` | Optional Persona topic slug, stored as `persona-topic:<digest>`. A supplied topic must match even on a global share. |
| `visibility` | New writes use `persona-visibility:private` or `persona-visibility:shared`. The host grants `private` to the owner for both kinds of records. A `shared` grant excludes private and categorized records. |

The digest is the lowercase SHA-256 hex of the JSON-encoded slug. Native strict tag groups filter before ranking. The adapter then verifies each fact and every observation parent against the current bank ledger, including document tags, metadata and project membership. Mixed-project observations are excluded.

New writes set an explicit observation scope with the managed tag, visibility, scope, any project tag and a hash of the source ID and epoch. Different days can consolidate only within the same source and generation. Document and topic tags stay on the source facts. Each parent must independently pass the requested topic and authorization checks. A valid provider `mentioned_at` supplies the entry update time.

For chat replacements the host sends an optional `epoch` and a full list of opaque day segments in `epoch_segments`. The ledger waits for a verified document in that epoch for every listed segment before superseding older epochs of the same source. Missing or skipped days keep the old documents available. Untagged legacy epochs require a separate migration. Recall excludes superseded document tags before ranking. Observations without document tags still require a post-recall check of every parent.

Old ledgers stay in place. Reads verify original tags and interpret `assistant_only` and `owner_only` as private and `shared_with_workers` as shared. Legacy project scopes, project source IDs and overloaded topic slugs supply missing project coordinates. Authorized document tags select older records and global shares without a native project tag.

Lifecycle calls require `contribution: "hindsight-memory"` and `contract_version: 2`. Retain accepts an optional `context` of up to 4,096 bytes. Legacy object scopes, string audiences, `space_id` and the main-space assistant flag remain supported. An explicit worker, guest or space audience cannot request private reads. Older topic-as-project worker requests retain the topic-less global share exception.

| RPC | Behavior |
| --- | --- |
| `memory.experimental_supersede` | Opt-in, coordinate-only notification for an unavailable or restricted summary. Under the bank lock, hide matching documents and pending writes through the specified revision using the existing superseded flag. No remote deletion, replacement text or history replay. Older writers without this manifest method keep the previous behavior. |
| `memory.retain` | Upsert a source segment with a positive monotonic `source_revision`. The document ID is derived from `source_id` and optional `segment`, independent of revision. The adapter persists a provider UUID for each attempt before submitting an asynchronous replacement, polls it, and verifies the document hash and metadata before committing a receipt. Retrying an unresolved submission reuses its UUID. A confirmed failure lets a retry submit a new attempt. A conflicting or older revision is rejected. |
| `memory.recall` | Apply strict compound scope and visibility filters and verify returned document metadata and observation parents against the local authorization/lineage ledger. When all of an observation's source facts are also authorized results, return their full text once at the first linked rank. Return provenance and a version for each candidate. An unavailable provider yields an empty degraded response. |
| `memory.forget` | Delete a source by its portable coordinate and report the remaining count after verification. |
| `memory.purge` | Fence the bank, drain its jobs, persist reverse lineage, delete the target document, explicitly delete affected mental models, and verify absence from memory detail/list, observation history, strict recall, model detail/history and tracked operation records. |
| `memory.receipt` | Read the stored completed or pending receipt for an authorized operation. Retry the original request to resume a pending operation. |

A retention request carries text and the source's explicit classification (`categories`, which can be an empty list for general information). A source's scope, visibility and classification are fixed for its document identity. The host coordinates a purge and new authorized identity for changed disclosure boundaries. Revision fences and tombstones survive a process restart. Each bank has an atomically persisted, locked ledger in the host's extension data directory. The adapter rejects symlinked or non-regular ledger paths and ledgers larger than 16 MiB. The ledger holds identifiers, versions, digests, lineage and receipts; source text and API keys are not stored there. The adapter refuses to open an existing bank as a new writer when the ledger is missing and sends `memory.changed` when an operation is fenced or committed, so the host can invalidate its cached entries. The reasons `retain_pending` and `retain_complete` leave a read in flight alone, because every answer is authorized against the newest ledger before it returns. Any other reason ends such reads.

Recall and `memory.entries` continue to use committed records while a normal retain is pending. The retain intent and any provider records from that attempt stay excluded until document readback commits the ledger record. A pending purge, rebuild fence, or unverified ledger state blocks the reply.

As of version `0.1.11`, a subsequent retain or purge can reconcile a pending retain. Completion requires the provider operation and document readback. A missing or failed operation releases the pending fence. Failed attempts remain tracked for deletion, and reads use committed documents only. Operations still running or with an uncertain outcome keep the writer fence in place without hiding unrelated committed reads.

As of version `0.1.12`, a purge reads only the records this adapter manages, so its cost no longer depends on other data in the bank. A retry of a pending purge may carry a higher `source_revision`.

As of version `0.1.13`, retain releases the ledger lock before bank creation, operation polling and document readback. It revalidates the intent under the lock and holds the lock across submission, so a concurrent purge cannot abandon the intent while the provider write is in flight. Concurrent reads can query Hindsight without observing `bank_pending`; only committed document records are projected, while purge fences remain strict.

## Deletion and recovery boundary

Hindsight 1.3.3 can retain mental-model text and its history after the source document has been deleted. The adapter keeps the affected model identities and explicitly deletes each model, requiring both the detail and history readbacks to return HTTP 404. A refresh alone is insufficient. It also verifies source facts and derived observations, erases tracked terminal provider operations, and records a source tombstone so old writes cannot revive the document.

An incomplete deletion returns `pending`. Models absent from the local ledger and their histories are outside the deletion receipt. The adapter skips them and logs a warning with their count. Owners must review those copies separately. A managed model with inconsistent bank or scope tags, unknown observation lineage, or an unconfirmed model submission, requires a bank rebuild and keeps the bank fenced. The host must retain its original sources, coordinate removal of the affected bank, and reconstruct only still-authorized data in a new dataset. The adapter does not autonomously destroy an entire bank or grant primary engine admission. The receipt covers the checked API-visible document, fact, observation, model and operation surfaces; provider audit history, service backups and physical deletion require separate retention and compliance evidence. Existing Hindsight banks without the adapter's ledger are not imported by this version.

Disabling the extension stops requests. Keep the extension data directory and provider data until the host has coordinated deletion or an independently verified migration. Changing endpoint or dataset selects another ledger and bank namespace.

## Tests

Run the focused mock tests from the repository root.

```sh
go -C extensions/hindsight-memory test -count=1 -run '^(TestHindsightBankAndScopeIsolation|TestHindsightRetainRevisionAndResume|TestHindsightPurgeReadbackAndRetry|TestHindsightTimeout|TestHindsightRPCAndConfig)$' .
```

The real integration test is skipped unless `HINDSIGHT_TEST_URL` is set. It requires a loopback Hindsight 1.3.3 service with functional extraction, embeddings, observation consolidation and reflection. Each run creates random synthetic banks and deletes them with readback, including on failure.

```sh
HINDSIGHT_TEST_URL=http://127.0.0.1:18888 \
  go -C extensions/hindsight-memory test -count=1 -timeout=18m -run '^TestHindsightLiveLifecycle$' -v .
```

The remaining repository-wide checks are left to CI.
