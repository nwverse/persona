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
  `clear_floor` (causal sequence floor, `0` when none), `optimistic` (local `OptimisticBubble`s) and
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

### Events

| Event | Meaning |
| --- | --- |
| `hub_emits_feed {card}` | The hub emits a feed card (queued for WebSocket delivery; missed while disconnected). |
| `node_emits_user_item {item}` / `node_emits_assistant_item {item}` | The node emits a transcript item. |
| `deliver_ws_feed {id}` / `deliver_ws_item {id}` | WebSocket delivery of one feed card or item; out-of-order and duplicate frames are allowed and deduplicated by id. |
| `disconnect` / `reconnect` | The connection drops or returns. |
| `catch_up_feed {ids}` / `catch_up_items {ids}` | Non-resume catch-up resends all entries known to the hub or node (`ids` must equal the emitted log); already-visible ids are deduplicated. |
| `prepend_transcript_page {items}` / `prepend_feed_page {cards}` | Older history page arrives (for example to make an `after_item_id` anchor visible). |
| `deliver_optimistic_bubble {bubble}` | The local optimistic bubble renders immediately. |
| `user_send_accepted {id}` | The hub accepted the optimistic send. |
| `echo_user_item {item}` | The authoritative echo arrives; it replaces the optimistic bubble with the same `echo_of` id 1:1 and leaves one inline item. |
| `resolve_anchor {id}` | Resolves an explicit `after_item_id` anchor. It is valid only when the card is received and the anchor item is visible in the transcript; otherwise the card stays held (U7-ANCHOR-RESOLUTION). |
| `settle_fallback {id}` | Deterministic settled fallback for a held card (U7-SETTLED-LIVENESS); it places the card after all known user items and never before one. |
| `clear_floor {seq}` | Advances the clear floor; entries with causal sequence below `seq` are dropped (U7-CONVERGENCE). Received cards use their resolved anchor turn, settled fallback turn, or for unsettled cards `anchor_turn`; an unsettled card is dropped when `anchor_turn < floor`, matching the L1 model. |
| `branch_rewind {to_turn, replacement}` | Authoritative atomic rewrite: removes items/cards above `to_turn` and installs replacement items/cards in the same step; replacement cards whose anchor is visible resolve atomically. It is the only rewrite that clears the monotonic placement epoch. |
| `render_timeline` | Recomputes the rendered order; no state change (kept for explicit checkpoints). |

## Ordering key (U7-PRECISION)

One ordering key is used per sort and clip:

1. With `hub.causal_fields: true` and a causal key, order by
   `(causal_seq, role_rank, time_bucket, time_value_ns, id)`:
   - `causal_seq`: the item's `causal_seq` (or `turn`), the resolved card's anchor item turn, the
     settled fallback card's highest visible user turn (`0` when none), or the optimistic bubble's turn.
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
`final_order`, `forbidden_before`, causal precedence, unique inline ids, clear floor, settled
fallback placement, monotonic placement, the skew cases against wall-clock ordering, the untimed
Unknown rule and the legacy out-of-band separation.
