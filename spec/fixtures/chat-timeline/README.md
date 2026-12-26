# Chat timeline causal ordering contract fixtures (U7)

Shared cross-client fixtures pinning the U7 chat timeline causal ordering and convergence contract
(`docs/review/ux-invariants.md`, `docs/operations/dual-track-verification.md`) for the hub, the Web,
Apple, Android and HarmonyOS clients. They are machine-verifiable data only: this change adds no
production Server or client code (Wave 5 PR 2 adds the Server side and Wave 5 PR 3-6 adopt the
contract on the four clients).

## Files

| File | Purpose |
| --- | --- |
| `schema.json` | JSON Schema (draft 2020-12 subset used by `scripts/test/test_extension_schema.py`) for `cases.json`. |
| `cases.json` | `{"version": 1, "cases": [...]}` with the 13 required scenarios. |
| `scripts/test/test_chat_timeline_fixtures.py` | Pure Python standard-library validator: schema check plus a reference replay of every event sequence and every expected field. |

## Case shape

- `name`: stable snake_case scenario id; all 13 names below are required.
- `description`: what contract rule the case pins.
- `hub`: `{"causal_fields": bool, "clock_skew": "none" | "hub_behind_node" | "node_behind_hub"}`.
  `causal_fields: false` models an older hub that sends no causal fields; the client falls back to
  wall-clock ordering without fabricating anchors (U7-BACKWARD-COMPAT). This safe legacy-hub
  fallback is verified here; the L1 TLA+ `CausalAware = FALSE` mode is a deliberately buggy
  ablation (it triggers `NoUnanchoredCardFlash`), not the legacy-hub path.
- `initial`: the starting client state. All lists are ordered and deterministic:
  `transcript` (visible `Item`s), `feed` (received `FeedCard`s), `held`, `resolved`, `settled`,
  `clear_floor` (inclusive minimum kept effective causal sequence, `0` when none; see
  "Wire `clear_floor_seq` mapping" below), `optimistic` (local `OptimisticBubble`s) and
  the optional `out_of_band` list of `{surface, id}` entries for Dock, Tray, Decision and fixed Plan
  surfaces.
- `events`: ordered operations applied to the reference model. An event may carry a `checkpoint`
  name; `expected.held_after_<checkpoint>` is the sorted list of held feed card ids right after that
  event.
- `expected`:
  - `final_order`: the rendered inline entry ids after the last event, in causal order.
  - `forbidden_before`: non-empty pairs `[first, second]`; both ids must be in `final_order` and
    `first` must NOT appear before `second`. Every pair is checked, so none can be vacuous.
  - `held_after_<checkpoint>`: one key per event checkpoint (at least one per case); no other keys.

### Entry records

- `Item`: `{"id", "role": "user" | "assistant", "turn", "causal_seq"?, "at_ns", "at_ms"}`.
  `turn` is the 1-based conversation turn. `causal_seq` is optional (older hubs omit it or send null).
- `FeedCard`: `{"id", "kind": "card", "causal_seq"?, "after_item_id"?, "at_ns", "at_ms"}`.
  `after_item_id` is the explicit causal anchor item. An unanchored or legacy card omits it or sends null.
- `OptimisticBubble`: `{"id", "echo_of", "turn", "causal_seq"?, "at_ns", "at_ms"}`. The local bubble id
  (`opt:u2`) is distinct from the authoritative echo id (`u2`) and is removed 1:1 on the echo.

### Effective causal sequence

One ordering and clipping key is used everywhere (U7-PRECISION):

- An `Item` or `OptimisticBubble` uses its positive integer `causal_seq` when present, otherwise its
  `turn`.
- A resolved `FeedCard` uses its visible anchor item's effective causal sequence; if the anchor is not
  visible, its own positive integer `causal_seq`, otherwise `0`.
- A settled fallback `FeedCard` uses the highest effective causal sequence among visible user items
  (`0` when none).
- Any other received `FeedCard` uses its visible anchor item's effective causal sequence; otherwise its
  own positive integer `causal_seq`, otherwise `0`.

An anchored card therefore inherits its anchor's effective causal sequence, never the anchor's raw
`turn` when `causal_seq` differs. Every clear-floor and branch-rewind clip compares this effective
causal sequence (never raw `turn` alone); `clear_floor` keeps entries with effective causal sequence
`>= clear_floor`, and `branch_rewind` with `to_turn` keeps entries whose effective causal sequence is
`<= to_turn`.

### Events

| Event | Meaning |
| --- | --- |
| `hub_emits_feed {card}` | The hub emits a feed card (queued for WebSocket delivery; missed while disconnected). |
| `node_emits_user_item {item}` / `node_emits_assistant_item {item}` | The node emits a transcript item. |
| `deliver_ws_feed {id}` / `deliver_ws_item {id}` | WebSocket delivery of one feed card or item; out-of-order and duplicate frames are allowed and deduplicated by id. |
| `disconnect` / `reconnect` | The connection drops or returns. |
| `catch_up_feed {ids}` / `catch_up_items {ids}` | Non-resume catch-up resends all entries known to the hub or node (`ids` must equal the emitted log); already-visible ids are deduplicated. After a `branch_rewind` the logs are the authoritative post-rewind history, so retracted entries are not resent and replacement entries are. |
| `prepend_transcript_page {items}` / `prepend_feed_page {cards}` | Older history page arrives (for example to make an `after_item_id` anchor visible). |
| `deliver_optimistic_bubble {bubble}` | The local optimistic bubble renders immediately. |
| `user_send_accepted {id}` | The hub accepted the optimistic send. |
| `echo_user_item {item}` | The authoritative echo arrives; it replaces the optimistic bubble with the same `echo_of` id 1:1 and leaves one inline item. |
| `resolve_anchor {id}` | Resolves an explicit `after_item_id` anchor. It is valid only when the card is received and the anchor item is visible in the transcript; otherwise the card stays held (U7-ANCHOR-RESOLUTION). |
| `settle_fallback {id}` | Deterministic settled fallback for a held card (U7-SETTLED-LIVENESS); it places the card after all known user items and never before one. |
| `clear_floor {seq}` | Advances the inclusive clear floor (`seq` is the minimum kept effective causal sequence, `minimum: 1` with no upper cap); every transcript item, optimistic bubble and feed card with effective causal sequence below `seq` is dropped (U7-CONVERGENCE), and accepted state is pruned for any dropped optimistic bubble. Received cards use their effective causal sequence: a resolved anchored card inherits its visible anchor's effective causal sequence, a settled fallback card uses the highest visible user effective causal sequence, and any other card uses its visible anchor's effective causal sequence, else its own `causal_seq`, else `0`; an unsettled card is dropped when that effective causal sequence is below the floor, matching the L1 model. |
| `branch_rewind {to_turn, replacement}` | Authoritative atomic rewrite with `to_turn` as an inclusive effective-causal-sequence boundary: removes transcript items, optimistic bubbles and cards with effective causal sequence above `to_turn` (and cards anchored to a removed item), prunes accepted state for any removed optimistic bubble, prunes the same retracted entries from the authoritative node and hub logs (including missed or in-flight entries), and installs replacement items/cards into the transcript/received state and the node/hub logs in the same step. Replacement items/cards are always recorded in the logs; a replacement item below `clear_floor` stays out of the transcript. For every replacement card id, any prior `resolved`/`settled` state is discarded first; a replacement card below `clear_floor` is also removed from received state, otherwise it is received and resolves atomically iff `hub.causal_fields` is true and its anchor is visible. It is the only rewrite that clears the monotonic placement epoch. |
| `render_timeline` | Recomputes the rendered order; no state change (kept for explicit checkpoints). |

## Ordering key (U7-PRECISION)

One ordering key is used per sort and clip:

1. With `hub.causal_fields: true` and a causal key, order by
   `(causal_seq, role_rank, time_bucket, time_value_ns, id)`:
   - `causal_seq`: each entry's effective causal sequence as defined above: an item or
     optimistic bubble uses its positive integer `causal_seq` when present, else `turn`; a
     resolved card uses its visible anchor item's effective causal sequence; a settled fallback
     card uses the highest visible user effective causal sequence (`0` when none); any other
     card uses its visible anchor item's effective causal sequence, else its own `causal_seq`,
     else `0`.
   - `role_rank`: user `0`, assistant `1`, feed card `2`. This keeps a user item before its turn's
     card and the card before the next user item: `pos(u_T) < pos(c) < pos(u_{T+1})`.
   - `time_bucket`: `0` when `at_ns > 0` or `at_ms > 0`, else `1` (`Unknown`: missing, null, `<= 0`
     or invalid, never Epoch `0`).
   - `time_value_ns`: `at_ns` when `at_ns > 0`, else `at_ms * 1_000_000` when `at_ms > 0`, else `0`
     (with `time_bucket = 1` it sorts after every known time). Nanoseconds are never banded ahead of
     millisecond-only values; both use the same nanosecond scale.
   - `id`: stable lexicographic tie-break.
2. With `hub.causal_fields: false` (legacy hub), or an entry with no causal key, order by
   `(time_bucket, time_value_ns, id)` only. No anchor is fabricated.

Feed cards with a causal anchor stay held until `resolve_anchor` makes the anchor visible; cards with
no causal anchor stay held until `settle_fallback` (or until a legacy hub's wall-clock fallback
renders them directly). A held card is never rendered inline.

## Wire `clear_floor_seq` mapping

`docs/protocol/protocol.md` (`### Direction conversation clearing`) defines the wire
`clear_floor_seq` as an **exclusive** lower bound for default item reads: retained items satisfy
`seq > clear_floor_seq` (paging above the boundary requests `before_seq=<clear_floor_seq + 1>`).
This fixture contract's `clear_floor` is the **inclusive** minimum kept effective causal sequence:
retained entries satisfy `effective_causal_seq >= clear_floor`. The exact mapping is therefore:

- active clear floor with wire `clear_floor_seq = N`: `clear_floor = N + 1`;
- no active clear floor: `clear_floor = 0`.

The schema keeps `minimum: 0` on `initial.clear_floor`, `minimum: 1` on the `clear_floor` event
`seq`, and no artificial upper cap on either (matching `causal_seq`, which has `minimum: 1` and no
upper cap). `branch_rewind.to_turn` likewise has `minimum: 0` and no artificial upper cap, since it
is an inclusive effective-causal-sequence boundary.

## The 13 scenarios

| Scenario | Contract clause | Expected outcome |
| --- | --- | --- |
| `feed_before_delayed_user_echo` | U7-CAUSAL-PRECEDENCE, U7-UNANCHORED-HOLD | Card held until the delayed user echo and anchor resolution; final `u1, f1`. |
| `hub_behind_node_clock_skew` | U7-CAUSAL-PRECEDENCE | Node clock ahead of hub; causal order `u1, f1` beats wall-clock `f1, u1`. |
| `node_behind_hub_clock_skew` | U7-CAUSAL-PRECEDENCE | Node clock behind hub; causal order `u1, f1, u2` beats wall-clock `u1, u2, f1`. |
| `ws_out_of_order_and_duplicate` | U7-CONVERGENCE | Out-of-order and duplicate frames deduplicate and converge to `u1, f1, u2`. |
| `reconnect_non_resume_catchup` | U7-CONVERGENCE | Non-resume catch-up resends all entries; held card resolves; converges to `u1, f1, u2`. |
| `optimistic_send_then_echo` | U4/U7 convergence | Optimistic bubble replaced 1:1 by the echo; final `u1, u2`. |
| `untimed_user_and_feed_item_no_epoch` | U7-PRECISION | Invalid `0`/null timestamps are Unknown, never Epoch; causal order `u1, f1, f2`. |
| `history_prepend_with_after_item_id` | U7-ANCHOR-RESOLUTION, U7-UNANCHORED-HOLD | Anchor out of window stays held; prepending the page resolves it; final `u1, a1, f1, u2`. |
| `clear_floor_drops_older_cards` | U7-CONVERGENCE | Clear floor 2 drops turn-1 items and card; final `u2, f2`. |
| `branch_rewind_atomic_replacement` | U7-MONOTONIC-STABILITY | Atomic replacement removes `u2, f2` and installs `u2b, f2b`; final `u1, f1, u2b, f2b`. |
| `settled_error_fallback_liveness` | U7-SETTLED-LIVENESS | Missing-anchor and unanchored cards settle after the known user item; final `u1, f1, f2`. |
| `same_ms_tiebreak_id_and_ns_precision` | U7-PRECISION | Same causal sequence: the A/B/C triple (`fa` at `1_000_000` ns, `fb` at ms 2000, `fc` at `2_000_000_100` ns) orders `A < B < C` (raw would give `B < A < C`, banded `A < C < B`), equal nanoseconds tie by id, and `f3` ms-only falls back to `2_000_000_000` ns; final `u1, fa, f3, fb, f1, f2, fc, f4`. |
| `legacy_hub_no_causal_fields_and_dock_separation` | U7-BACKWARD-COMPAT, U7-OUT-OF-BAND-SEPARATION | Legacy wall-clock fallback orders the A/B/C triple `fa, u1, f1, fb, fc, f2`; Dock/Tray/Decision/Plan entries add no inline position (`dock-only-1`/`tray-only-1` never enter `final_order`); `f1` is absent before `deliver_ws_feed("f1")` and appears exactly once after; duplicate delivery keeps one position per id. |

## Verification

```sh
python3 -B scripts/test/test_chat_timeline_fixtures.py -v
```

The validator checks `cases.json` against `schema.json`, requires exactly the 13 scenario names, and
replays every event sequence through the reference model, checking every held checkpoint,
`final_order`, `forbidden_before`, causal precedence by effective causal sequence, unique inline ids,
disjoint resolved/settled card states, accepted optimistic send pruning alongside clipped optimistic
bubbles, clear floor clipping by effective causal sequence (including a resolved card whose own
`causal_seq` exceeds the floor while its anchor is clipped), branch rewind log pruning and replacement
state reset, settled fallback placement, monotonic placement, the skew cases against wall-clock
ordering, the untimed Unknown rule and the legacy out-of-band separation. Synthetic regression cases
additionally cover anchors whose `causal_seq` differs from `turn`, both clear-floor clipping
directions, clipped-anchor before card fallback ordering, accepted optimistic send pruning on
clear floor and branch rewind, branch rewind followed by non-resume catch-up, and reused replacement
card ids for settled, resolved and below-clear-floor states.
