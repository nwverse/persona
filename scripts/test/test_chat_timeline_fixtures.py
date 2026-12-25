"""spec/fixtures/chat-timeline: U7 chat timeline causal ordering contract fixtures.

Run: python3 -B scripts/test/test_chat_timeline_fixtures.py -v

Validates cases.json against schema.json with the repository's standard-library schema validator, then replays every
event sequence through a small reference model of the cross-client contract documented in spec/fixtures/chat-timeline/README.md:
held checkpoints, the single ordering key (causal_seq -> ns -> ms fallback -> id; invalid time is Unknown, never
Epoch/0), clear floor, deterministic settled fallback, branch rewind, optimistic echo reconciliation, legacy hub
fallback and out-of-band surface separation. Every one of the 13 required scenarios must be present.
"""
import importlib.util
import json
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DIR = ROOT / "spec" / "fixtures" / "chat-timeline"
SCHEMA_PATH = DIR / "schema.json"
CASES_PATH = DIR / "cases.json"
README_PATH = DIR / "README.md"

REQUIRED_CASES = (
    "feed_before_delayed_user_echo",
    "hub_behind_node_clock_skew",
    "node_behind_hub_clock_skew",
    "ws_out_of_order_and_duplicate",
    "reconnect_non_resume_catchup",
    "optimistic_send_then_echo",
    "untimed_user_and_feed_item_no_epoch",
    "history_prepend_with_after_item_id",
    "clear_floor_drops_older_cards",
    "branch_rewind_atomic_replacement",
    "settled_error_fallback_liveness",
    "same_ms_tiebreak_id_and_ns_precision",
    "legacy_hub_no_causal_fields_and_dock_separation",
)
SKEW_CASES = {"hub_behind_node_clock_skew", "node_behind_hub_clock_skew"}
HELD_KEY = "held_after_"


def load_module(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / "test" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ext = load_module("test_extension_schema")


def valid_positive_int(value):
    return isinstance(value, int) and not isinstance(value, bool) and value > 0


def time_key(entry):
    """(time_bucket, time_value_ns): bucket 0 is known, bucket 1 is Unknown.

    time_value_ns is at_ns when positive, else at_ms * 1_000_000 when at_ms is positive, else 0
    with bucket 1. Nanoseconds and millisecond-only values share one nanosecond scale and are never
    banded separately; invalid or missing timestamps (0, negative, null) are Unknown, never Epoch 0.
    """
    ns = entry.get("at_ns")
    if valid_positive_int(ns):
        return (0, ns)
    ms = entry.get("at_ms")
    if valid_positive_int(ms):
        return (0, ms * 1_000_000)
    return (1, 0)


class State:
    def __init__(self, case):
        self.case = case
        self.hub_causal = bool(case["hub"]["causal_fields"])
        self.connected = True
        self.rewritten = False
        self.clear_floor = 0
        self.hub_log = {}
        self.node_log = {}
        self.inbox_feed = set()
        self.missed_feed = set()
        self.inbox_items = set()
        self.missed_items = set()
        self.received = {}
        self.transcript = {}
        self.optimistic = {}
        self.accepted = set()
        self.resolved = set()
        self.settled = set()
        self.out_of_band = list(case["initial"].get("out_of_band", []))

    def seed_initial(self, errors):
        initial = self.case["initial"]
        for item in initial["transcript"]:
            self.transcript[item["id"]] = item
            self.node_log[item["id"]] = item
        for card in initial["feed"]:
            self.received[card["id"]] = card
            self.hub_log[card["id"]] = card
        for bubble in initial["optimistic"]:
            self.optimistic[bubble["id"]] = bubble
        self.clear_floor = initial["clear_floor"]
        for key in ("held", "resolved", "settled"):
            for card_id in initial[key]:
                if card_id not in self.received:
                    errors.append(f"initial.{key}: {card_id} is not in initial.feed")
        for card_id in initial["resolved"]:
            self.resolved.add(card_id)
        for card_id in initial["settled"]:
            self.settled.add(card_id)
        if self.resolved & self.settled:
            errors.append("initial: resolved and settled overlap")
        expected_held = self.held_ids()
        if sorted(initial["held"]) != sorted(expected_held):
            errors.append(
                f"initial.held {sorted(initial['held'])} does not match received minus resolved/settled "
                f"{sorted(expected_held)}"
            )

    def visible_users(self):
        return [item for item in self.transcript.values()
                if item["role"] == "user" and item["turn"] >= self.clear_floor]

    def max_user_turn(self):
        turns = [item["turn"] for item in self.visible_users()]
        return max(turns) if turns else 0

    def anchor_turn(self, card):
        anchor_id = card.get("after_item_id")
        if anchor_id and anchor_id in self.transcript:
            return self.transcript[anchor_id]["turn"]
        seq = card.get("causal_seq")
        if valid_positive_int(seq):
            return seq
        return 0

    def card_turn(self, card):
        card_id = card["id"]
        if card_id in self.resolved:
            return self.anchor_turn(card)
        if card_id in self.settled:
            return self.max_user_turn()
        return self.anchor_turn(card)

    def held_ids(self):
        if not self.hub_causal:
            return set()
        return set(self.received) - self.resolved - self.settled

    def rendered(self):
        candidates = []
        for item in self.transcript.values():
            if item["turn"] < self.clear_floor:
                continue
            causal = item.get("causal_seq")
            causal = causal if valid_positive_int(causal) else item["turn"]
            role = 0 if item["role"] == "user" else 1
            candidates.append((item["id"], item, causal, role))
        for bubble in self.optimistic.values():
            if bubble["turn"] < self.clear_floor:
                continue
            causal = bubble.get("causal_seq")
            causal = causal if valid_positive_int(causal) else bubble["turn"]
            candidates.append((bubble["id"], bubble, causal, 0))
        if self.hub_causal:
            for card_id in sorted(self.resolved):
                card = self.received[card_id]
                if self.card_turn(card) >= self.clear_floor:
                    candidates.append((card_id, card, self.card_turn(card), 2))
            for card_id in sorted(self.settled):
                card = self.received[card_id]
                if self.card_turn(card) >= self.clear_floor:
                    candidates.append((card_id, card, self.card_turn(card), 2))
        else:
            for card_id in sorted(self.received):
                card = self.received[card_id]
                if self.card_turn(card) >= self.clear_floor:
                    candidates.append((card_id, card, 0, 2))

        def sort_key(entry):
            entry_id, record, causal, role = entry
            bucket, value = time_key(record)
            if self.hub_causal:
                return (0, causal, role, bucket, value, entry_id)
            return (1, 0, 0, bucket, value, entry_id)

        return [entry_id for entry_id, _record, _causal, _role in sorted(candidates, key=sort_key)]

    def wall_clock_rendered(self):
        """Wall-clock-only ordering over the same rendered entries (ignores causal keys)."""
        entries = []
        for entry_id in self.rendered():
            record = self.transcript.get(entry_id) or self.received.get(entry_id) or self.optimistic.get(entry_id)
            bucket, value = time_key(record)
            entries.append(((bucket, value, entry_id), entry_id))
        return [entry_id for _key, entry_id in sorted(entries)]


def check_state_invariants(state, rendered_ids, placed_after, errors, where):
    if len(rendered_ids) != len(set(rendered_ids)):
        errors.append(f"{where}: duplicate inline ids in {rendered_ids}")
    for bubble in state.optimistic.values():
        if bubble["id"] in rendered_ids and bubble["echo_of"] in rendered_ids:
            errors.append(f"{where}: optimistic bubble {bubble['id']} rendered with echo {bubble['echo_of']}")
    index = {entry_id: position for position, entry_id in enumerate(rendered_ids)}
    for card_id in sorted(state.resolved):
        card = state.received[card_id]
        anchor_id = card.get("after_item_id")
        if not anchor_id or anchor_id not in index or card_id not in index:
            continue
        if index[anchor_id] > index[card_id]:
            errors.append(f"{where}: resolved card {card_id} sorts before its anchor {anchor_id}")
        anchor_turn = state.transcript[anchor_id]["turn"]
        next_users = [item["id"] for item in state.transcript.values()
                      if item["role"] == "user" and item["turn"] > anchor_turn and item["id"] in index]
        if next_users:
            next_id = min(next_users, key=lambda item_id: state.transcript[item_id]["turn"])
            if index[card_id] > index[next_id]:
                errors.append(f"{where}: resolved card {card_id} sorts after next user {next_id}")
    for card_id in sorted(state.settled):
        if card_id not in index:
            continue
        for user in state.visible_users():
            if user["id"] in index and index[user["id"]] > index[card_id]:
                errors.append(f"{where}: settled fallback {card_id} sorts before known user {user['id']}")
    if not state.rewritten:
        for card_id, anchor_id in placed_after:
            if card_id in index and anchor_id in index and index[anchor_id] > index[card_id]:
                errors.append(f"{where}: card {card_id} jumped before {anchor_id} without a rewrite")
    for entry_id in rendered_ids:
        record = state.transcript.get(entry_id) or state.received.get(entry_id) or state.optimistic.get(entry_id)
        if record is None:
            errors.append(f"{where}: rendered entry {entry_id} has no source record")
            continue
        if entry_id in state.transcript:
            turn = record["turn"]
        elif entry_id in state.optimistic:
            turn = record["turn"]
        else:
            turn = state.card_turn(record)
        if turn < state.clear_floor:
            errors.append(f"{where}: rendered entry {entry_id} is below clear floor {state.clear_floor}")
    for card_id in state.received:
        if state.card_turn(state.received[card_id]) < state.clear_floor:
            errors.append(f"{where}: received card {card_id} is below clear floor {state.clear_floor}")
    for item in state.transcript.values():
        if item["turn"] < state.clear_floor:
            errors.append(f"{where}: visible item {item['id']} is below clear floor {state.clear_floor}")
    for card_id in sorted(state.resolved):
        card = state.received[card_id]
        anchor_id = card.get("after_item_id")
        if anchor_id and anchor_id in index and card_id in index and index[anchor_id] < index[card_id]:
            placed_after.add((card_id, anchor_id))


def apply_event(state, event, errors, where):
    kind = event["type"]
    if kind == "hub_emits_feed":
        card = event["card"]
        card_id = card["id"]
        if card_id in state.hub_log or card_id in state.received or card_id in state.inbox_feed:
            errors.append(f"{where}: duplicate hub feed emission {card_id}")
            return
        if card_id in state.missed_feed:
            errors.append(f"{where}: duplicate hub feed emission {card_id}")
            return
        state.hub_log[card_id] = card
        (state.inbox_feed if state.connected else state.missed_feed).add(card_id)
    elif kind in ("node_emits_user_item", "node_emits_assistant_item"):
        item = event["item"]
        item_id = item["id"]
        expected_role = "user" if kind == "node_emits_user_item" else "assistant"
        if item["role"] != expected_role:
            errors.append(f"{where}: {kind} item {item_id} has role {item['role']}")
            return
        if item_id in state.node_log or item_id in state.transcript or item_id in state.inbox_items:
            errors.append(f"{where}: duplicate node item emission {item_id}")
            return
        if item_id in state.missed_items:
            errors.append(f"{where}: duplicate node item emission {item_id}")
            return
        state.node_log[item_id] = item
        (state.inbox_items if state.connected else state.missed_items).add(item_id)
    elif kind == "deliver_ws_feed":
        card_id = event["id"]
        if card_id in state.inbox_feed:
            state.inbox_feed.remove(card_id)
        elif card_id in state.received:
            return  # duplicate frame deduplicated
        else:
            errors.append(f"{where}: deliver_ws_feed {card_id} is not in flight or received")
            return
        card = state.hub_log.get(card_id) or state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: deliver_ws_feed {card_id} has no card record")
            return
        if state.card_turn(card) < state.clear_floor:
            return
        state.received.setdefault(card_id, card)
    elif kind == "deliver_ws_item":
        item_id = event["id"]
        if item_id in state.inbox_items:
            state.inbox_items.remove(item_id)
        elif item_id in state.transcript:
            return  # duplicate frame deduplicated
        else:
            errors.append(f"{where}: deliver_ws_item {item_id} is not in flight or visible")
            return
        item = state.node_log.get(item_id) or state.transcript.get(item_id)
        if item is None:
            errors.append(f"{where}: deliver_ws_item {item_id} has no item record")
            return
        if item["turn"] < state.clear_floor:
            return
        state.transcript.setdefault(item_id, item)
    elif kind == "disconnect":
        if not state.connected:
            errors.append(f"{where}: disconnect while already disconnected")
        state.connected = False
    elif kind == "reconnect":
        if state.connected:
            errors.append(f"{where}: reconnect while already connected")
        state.connected = True
    elif kind == "catch_up_feed":
        if not state.connected:
            errors.append(f"{where}: catch_up_feed while disconnected")
            return
        ids = list(event["ids"])
        if sorted(ids) != sorted(state.hub_log):
            errors.append(f"{where}: non-resume catch_up_feed ids {sorted(ids)} != hub log {sorted(state.hub_log)}")
        for card_id in ids:
            card = state.hub_log.get(card_id)
            if card is None:
                errors.append(f"{where}: catch_up_feed unknown card {card_id}")
                continue
            state.missed_feed.discard(card_id)
            if state.card_turn(card) < state.clear_floor:
                continue
            state.received.setdefault(card_id, card)
    elif kind == "catch_up_items":
        if not state.connected:
            errors.append(f"{where}: catch_up_items while disconnected")
            return
        ids = list(event["ids"])
        if sorted(ids) != sorted(state.node_log):
            errors.append(f"{where}: non-resume catch_up_items ids {sorted(ids)} != node log {sorted(state.node_log)}")
        for item_id in ids:
            item = state.node_log.get(item_id)
            if item is None:
                errors.append(f"{where}: catch_up_items unknown item {item_id}")
                continue
            state.missed_items.discard(item_id)
            if item["turn"] < state.clear_floor:
                continue
            state.transcript.setdefault(item_id, item)
    elif kind == "prepend_transcript_page":
        for item in event["items"]:
            if item["turn"] < state.clear_floor:
                continue
            state.transcript.setdefault(item["id"], item)
    elif kind == "prepend_feed_page":
        for card in event["cards"]:
            if state.card_turn(card) < state.clear_floor:
                continue
            state.received.setdefault(card["id"], card)
    elif kind == "deliver_optimistic_bubble":
        bubble = event["bubble"]
        if bubble["id"] in state.optimistic or bubble["echo_of"] in state.transcript:
            errors.append(f"{where}: duplicate or already-echoed optimistic bubble {bubble['id']}")
            return
        state.optimistic[bubble["id"]] = bubble
    elif kind == "user_send_accepted":
        matches = [bubble for bubble in state.optimistic.values() if bubble["echo_of"] == event["id"]]
        if not matches:
            errors.append(f"{where}: user_send_accepted {event['id']} has no optimistic bubble")
            return
        state.accepted.add(event["id"])
    elif kind == "echo_user_item":
        item = event["item"]
        if item["role"] != "user":
            errors.append(f"{where}: echo_user_item {item['id']} is not a user item")
            return
        if item["id"] not in state.accepted:
            errors.append(f"{where}: echo_user_item {item['id']} arrived before user_send_accepted")
        for bubble_id in [bubble_id for bubble_id, bubble in state.optimistic.items()
                          if bubble["echo_of"] == item["id"]]:
            del state.optimistic[bubble_id]
        state.accepted.discard(item["id"])
        if item["turn"] >= state.clear_floor:
            state.transcript.setdefault(item["id"], item)
    elif kind == "resolve_anchor":
        card_id = event["id"]
        card = state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: resolve_anchor {card_id} is not received")
            return
        if not state.hub_causal:
            errors.append(f"{where}: resolve_anchor {card_id} on a legacy hub without causal fields")
            return
        anchor_id = card.get("after_item_id")
        if not anchor_id or anchor_id not in state.transcript:
            errors.append(f"{where}: resolve_anchor {card_id} anchor {anchor_id!r} is not visible")
            return
        if card_id in state.settled:
            errors.append(f"{where}: resolve_anchor {card_id} already settled")
            return
        state.resolved.add(card_id)
    elif kind == "settle_fallback":
        card_id = event["id"]
        card = state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: settle_fallback {card_id} is not received")
            return
        if card_id in state.resolved:
            errors.append(f"{where}: settle_fallback {card_id} already resolved")
            return
        state.settled.add(card_id)
    elif kind == "clear_floor":
        seq = event["seq"]
        if seq <= state.clear_floor:
            errors.append(f"{where}: clear_floor seq {seq} does not advance {state.clear_floor}")
        state.clear_floor = max(state.clear_floor, seq)
        state.transcript = {k: v for k, v in state.transcript.items() if v["turn"] >= state.clear_floor}
        state.optimistic = {k: v for k, v in state.optimistic.items() if v["turn"] >= state.clear_floor}
        for card_id in list(state.received):
            if state.card_turn(state.received[card_id]) < state.clear_floor:
                del state.received[card_id]
                state.resolved.discard(card_id)
                state.settled.discard(card_id)
        state.inbox_feed = {cid for cid in state.inbox_feed
                            if cid in state.hub_log and state.card_turn(state.hub_log[cid]) >= state.clear_floor}
        state.missed_feed = {cid for cid in state.missed_feed
                             if cid in state.hub_log and state.card_turn(state.hub_log[cid]) >= state.clear_floor}
        state.inbox_items = {iid for iid in state.inbox_items
                             if iid in state.node_log and state.node_log[iid]["turn"] >= state.clear_floor}
        state.missed_items = {iid for iid in state.missed_items
                              if iid in state.node_log and state.node_log[iid]["turn"] >= state.clear_floor}
    elif kind == "branch_rewind":
        to_turn = event["to_turn"]
        state.rewritten = True
        removed_items = {item_id for item_id, item in state.transcript.items() if item["turn"] > to_turn}
        state.transcript = {k: v for k, v in state.transcript.items() if v["turn"] <= to_turn}
        for card_id in list(state.received):
            card = state.received[card_id]
            anchor_id = card.get("after_item_id")
            drop = state.card_turn(card) > to_turn or (anchor_id in removed_items)
            if drop:
                del state.received[card_id]
                state.resolved.discard(card_id)
                state.settled.discard(card_id)
        state.optimistic = {k: v for k, v in state.optimistic.items() if v["turn"] <= to_turn}
        state.inbox_feed = {cid for cid in state.inbox_feed
                            if cid in state.hub_log and state.card_turn(state.hub_log[cid]) <= to_turn}
        state.missed_feed = {cid for cid in state.missed_feed
                             if cid in state.hub_log and state.card_turn(state.hub_log[cid]) <= to_turn}
        state.inbox_items = {iid for iid in state.inbox_items
                             if iid in state.node_log and state.node_log[iid]["turn"] <= to_turn}
        state.missed_items = {iid for iid in state.missed_items
                              if iid in state.node_log and state.node_log[iid]["turn"] <= to_turn}
        replacement = event["replacement"]
        for item in replacement["items"]:
            if item["turn"] >= state.clear_floor:
                state.transcript[item["id"]] = item
        for card in replacement["cards"]:
            if state.card_turn(card) < state.clear_floor:
                continue
            state.received[card["id"]] = card
            anchor_id = card.get("after_item_id")
            if anchor_id and anchor_id in state.transcript:
                state.resolved.add(card["id"])
    elif kind == "render_timeline":
        pass
    else:
        errors.append(f"{where}: unknown event type {kind!r}")


def simulate(case):
    errors = []
    state = State(case)
    state.seed_initial(errors)
    checkpoints = {}
    checkpoint_rendered = {}
    placed_after = set()
    for index, event in enumerate(case["events"]):
        where = f"{case['name']} event {index} ({event['type']})"
        apply_event(state, event, errors, where)
        rendered_ids = state.rendered()
        check_state_invariants(state, rendered_ids, placed_after, errors, where)
        checkpoint = event.get("checkpoint")
        if checkpoint is not None:
            if checkpoint in checkpoints:
                errors.append(f"{where}: duplicate checkpoint {checkpoint}")
            checkpoints[checkpoint] = sorted(state.held_ids())
            checkpoint_rendered[checkpoint] = list(rendered_ids)
    state.checkpoint_rendered = checkpoint_rendered
    return state, errors, checkpoints


class ChatTimelineFixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = json.loads(SCHEMA_PATH.read_text(encoding="utf-8"))
        cls.document = json.loads(CASES_PATH.read_text(encoding="utf-8"))
        cls.validator = ext.Validator({SCHEMA_PATH.name: cls.schema})
        cls.cases = {case["name"]: case for case in cls.document["cases"]}

    def test_files_exist(self):
        self.assertTrue(README_PATH.is_file())
        self.assertTrue(SCHEMA_PATH.is_file())
        self.assertTrue(CASES_PATH.is_file())

    def test_document_matches_schema(self):
        errors = self.validator.errors(self.schema, self.document, SCHEMA_PATH.name)
        self.assertEqual(errors, [])

    def test_all_thirteen_scenarios_present_once(self):
        names = [case["name"] for case in self.document["cases"]]
        self.assertEqual(len(names), len(REQUIRED_CASES))
        self.assertEqual(sorted(names), sorted(REQUIRED_CASES))
        self.assertEqual(len(set(names)), len(names))

    def test_expected_keys_are_held_checkpoints_and_final_fields(self):
        for case in self.document["cases"]:
            expected = case["expected"]
            checkpoint_names = {event["checkpoint"] for event in case["events"] if "checkpoint" in event}
            held_keys = {key for key in expected if key.startswith(HELD_KEY)}
            self.assertTrue(held_keys, f"{case['name']}: expected needs at least one held_after_* key")
            self.assertEqual(set(expected), held_keys | {"final_order", "forbidden_before"})
            self.assertEqual({key[len(HELD_KEY):] for key in held_keys}, checkpoint_names)
            self.assertTrue(expected["forbidden_before"],
                            f"{case['name']}: forbidden_before must be non-empty")

    def test_every_case_replays_to_expected_contract(self):
        for case in self.document["cases"]:
            with self.subTest(case=case["name"]):
                state, errors, checkpoints = simulate(case)
                self.assertEqual(errors, [])
                expected = case["expected"]
                for key, value in expected.items():
                    if not key.startswith(HELD_KEY):
                        continue
                    checkpoint = key[len(HELD_KEY):]
                    self.assertIn(checkpoint, checkpoints)
                    self.assertEqual(sorted(value), checkpoints[checkpoint],
                                     f"{case['name']} checkpoint {checkpoint}")
                final_order = state.rendered()
                self.assertEqual(final_order, expected["final_order"])
                self.assertEqual(len(final_order), len(set(final_order)))
                for pair in expected["forbidden_before"]:
                    first, second = pair
                    self.assertIn(first, final_order, f"{case['name']}: forbidden_before {pair} first missing")
                    self.assertIn(second, final_order, f"{case['name']}: forbidden_before {pair} second missing")
                    self.assertGreater(final_order.index(first), final_order.index(second),
                                       f"{case['name']}: forbidden_before {pair} violated in {final_order}")

    def test_clock_skew_cases_actually_differ_from_wall_clock(self):
        for name in sorted(SKEW_CASES):
            case = self.cases[name]
            self.assertNotEqual(case["hub"]["clock_skew"], "none")
            state, errors, _checkpoints = simulate(case)
            self.assertEqual(errors, [])
            self.assertNotEqual(state.wall_clock_rendered(), case["expected"]["final_order"],
                                f"{name}: fixture must exercise causal ordering against wall-clock skew")

    def test_untimed_entries_are_unknown_never_epoch(self):
        case = self.cases["untimed_user_and_feed_item_no_epoch"]
        entries = []
        for event in case["events"]:
            for key in ("card", "item", "bubble"):
                if key in event:
                    entries.append(event[key])
            for key in ("items", "cards"):
                entries.extend(event.get(key, []))
        invalid = [entry for entry in entries
                   if entry.get("at_ns") in (0, None) or entry.get("at_ms") in (0, None)]
        self.assertTrue(invalid, "untimed fixture must carry invalid or missing timestamps")
        for entry in entries:
            ns, ms = entry.get("at_ns"), entry.get("at_ms")
            if ns in (0, None) and ms in (0, None):
                self.assertEqual(time_key(entry), (1, 0), f"{entry['id']} must be Unknown")
            elif ns in (0, None):
                self.assertEqual(time_key(entry), (0, ms * 1_000_000))
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.rendered(), ["u1", "f1", "f2"])

    def test_legacy_hub_fallback_and_out_of_band_separation(self):
        case = self.cases["legacy_hub_no_causal_fields_and_dock_separation"]
        self.assertFalse(case["hub"]["causal_fields"])
        out_of_band = case["initial"]["out_of_band"]
        surfaces = {entry["surface"] for entry in out_of_band}
        self.assertEqual(surfaces, {"dock", "tray", "decision", "plan"})
        out_of_band_ids = {entry["id"] for entry in out_of_band}
        self.assertTrue({"dock-only-1", "tray-only-1"} <= out_of_band_ids)
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        final_order = case["expected"]["final_order"]
        self.assertEqual(state.rendered(), final_order)
        self.assertEqual(state.wall_clock_rendered(), final_order)
        self.assertTrue(case["expected"]["forbidden_before"])
        for entry in out_of_band:
            self.assertLessEqual(final_order.count(entry["id"]), 1,
                                 f"out-of-band {entry['surface']}:{entry['id']} must not add an inline position")
            if entry["id"] in ("dock-only-1", "tray-only-1") or entry["surface"] in ("decision", "plan"):
                self.assertNotIn(entry["id"], final_order)
        before = state.checkpoint_rendered["before_f1_delivery"]
        after = state.checkpoint_rendered["after_f1_delivery"]
        self.assertNotIn("f1", before, "f1 must not be inline before deliver_ws_feed(f1)")
        self.assertEqual(after.count("f1"), 1, "f1 must be inline exactly once after delivery")
        self.assertEqual(final_order.count("f1"), 1)
        self.assertEqual(state.held_ids(), set())

    def test_optimistic_echo_reconciles_one_to_one(self):
        case = self.cases["optimistic_send_then_echo"]
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        final_order = case["expected"]["final_order"]
        self.assertEqual(state.rendered(), final_order)
        self.assertNotIn("opt:u2", final_order)
        self.assertEqual(final_order.count("u2"), 1)

    def test_clear_floor_and_branch_rewind_replacements(self):
        clear_case = self.cases["clear_floor_drops_older_cards"]
        state, errors, _checkpoints = simulate(clear_case)
        self.assertEqual(errors, [])
        for old in ("u1", "a1", "f1"):
            self.assertNotIn(old, state.rendered())
        self.assertEqual(state.rendered(), ["u2", "f2"])
        rewind_case = self.cases["branch_rewind_atomic_replacement"]
        state, errors, _checkpoints = simulate(rewind_case)
        self.assertEqual(errors, [])
        self.assertTrue(state.rewritten)
        self.assertNotIn("u2", state.rendered())
        self.assertNotIn("f2", state.rendered())
        self.assertEqual(state.rendered(), ["u1", "f1", "u2b", "f2b"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
