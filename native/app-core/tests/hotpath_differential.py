"""Opt-in byte comparison of two trusted host libraries through the existing C ABI. No generated goldens."""

import argparse
import ctypes as c
import json
import random
import runpy
from collections import Counter
from itertools import product
from pathlib import Path


ROOT = Path(__file__).resolve().parents[3]
SEED = 52526
NATIVE_SEED = 52776
NATIVE = {
    "reply_language": 22,
    "look_colors": 5,
    "navigation": 7,
    "usage_windows": 5,
    "agent_names": 33,
    "injected": 18,
    "star_prompt": 13,
}
SHARED_SEED = 52886
SHARED = {
    "forward": 12,
    "time_rule": 12,
    "input_clip": 42,
    "todo_counts": 11,
    "pref_scope": 27,
    "file_types_ext": 12,
    "file_types": 6,
}
REPLAY_SEED = 52970
REPLAYS = {
    "rewind_edit": 70,
    "graph_layout": 19,
    "minutes_wait": 27,
    "prompt_cache": 6,
    "agent_bots": 13,
    "attention": 6,
}
FIXTURES = {
    **REPLAYS,
    **SHARED,
    **NATIVE,
    "side_fold": 15,
    "background_fold": 20,
    "fold_changes": 13,
    "fold_sources": 11,
    "deep_links": 122,
    "link_routing": 50,
    "model_names": 164,
    "file_kinds": 426,
    "card_actions": 37,
    "permission_title": 16,
    "counts_views": 14,
    "token_count": 26,
    # Session search shares the model reference parser, but not the display label.
    "session_search": 34,
}


class Buffer(c.Structure):
    _fields_ = [("data", c.c_void_p), ("length", c.c_size_t), ("capacity", c.c_size_t)]


def projectors(path):
    lib = c.CDLL(str(path.resolve(strict=True)))
    free = lib.persona_core_bytes_free
    free.argtypes, free.restype = [Buffer], None

    def bind(domain):
        project = getattr(lib, "persona_core_project_" + domain)
        project.argtypes, project.restype = [c.POINTER(c.c_uint8), c.c_size_t], Buffer

        def run(raw):
            # The ABI takes bytes with an explicit length, including embedded NULs.
            data = (c.c_uint8 * len(raw)).from_buffer_copy(raw)
            result = project(data, len(raw))
            if result.length > result.capacity or (result.length and not result.data):
                raise ValueError(f"{domain}: invalid output buffer")
            try:
                return c.string_at(result.data, result.length) if result.length else b""
            finally:
                free(result)

        return run

    return {name: bind(name) for name in FIXTURES}


def load(name):
    return json.loads((ROOT / "spec/fixtures" / name).read_bytes())


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode()


def native_fixtures():
    for row in load("reply-language/cases.json")["cases"]:
        yield "reply_language", row["input"], row["expected"]
    rgba = runpy.run_path(str(Path(__file__).with_name("look_colors_rgba.py")))["rgba"]
    for row in load("look-colors/cases.json")["cases"]:
        png = (ROOT / "spec/fixtures/look-colors" / row["file"]).read_bytes()
        yield "look_colors", rgba(png), row["expected_seed"]
    manifest = json.loads(Path(__file__).with_name("sidebar_usage_manifest.json").read_bytes())
    sidebar = load("navigation/sidebar-default-hidden.json")["cases"]
    for row, sections in zip(sidebar, manifest["sections"], strict=True):
        yield "navigation", row["input"], dict(row["expected"], sections=sections)
    aliases = load("navigation/sidebar-page-aliases.json")
    web = aliases["web"]
    for pages in (web, web | aliases["harmonyAliases"]):
        yield "navigation", {"pages": pages}, web
    usage = load("usage-windows/visibility.json")
    now, accounts, rows = usage["now"], usage["accounts"], manifest["usage_windows"]
    yield "usage_windows", dict(now=now, accounts=accounts), dict(visible=usage["visible"], rows=rows)
    for account, expected in zip(accounts, rows, strict=True):
        yield "usage_windows", dict(now=now, account=account), expected["stale"]
    names = load("agent-names/names.json")["names"]
    kinds = manifest["agent_names"]
    for reader in ("session", "apple_usage", "android_usage"):
        yield "agent_names", dict(reader=reader, kinds=kinds), [names[kind] for kind in kinds]
        for kind in kinds:
            yield "agent_names", dict(reader=reader, kind=kind), names[kind]
    split = load("injected/split/lost_tasks.json")
    messages = load("injected/cases.json")["cases"]
    current = [m for m in messages if m["name"] not in split["replaces"]] + split["cases"]
    if messages[11]["input"] != current[-1]["input"] or messages[11]["name"] != current[-1]["name"]:
        raise AssertionError("expected the same restart request with the current wording")
    for row in current:
        yield "injected", row["input"], row["expected"]
    for row in load("star-prompt/cases.json")["cases"]:
        yield "star_prompt", {k: row[k] for k in ("state", "event", "now")}, row["expected"]


EXTENSIONS = [".ts", ".mts", ".cts", "ts", ".TS", ".Mts", ".m2ts", ".js", ".tsx", "x.ts", "", ".ts\0"]
SECTIONS = ["needs_you", "can_wait", "working", "waiting", "todo", "just_finished", "someday", "done"]


def filed(case):
    # The reader needs the existing placement of each row, not the expected totals.
    sections = {key: section for section, ids in (case["expected"].get("order") or {}).items() for key in ids}
    rows = []
    for todo in case["input"]["todos"]:
        section = sections.pop(todo["id"])
        ask, delivery = todo.get("ask") or {}, todo.get("delivery") or {}
        held = ask.get("outcome") == "decide" and ask.get("for_briefing")
        rows.append(dict(
            id=todo["id"], part_of=todo.get("part_of"), project=todo.get("project"), section=section,
            closed=todo.get("done_at") is not None and section in ("done", "just_finished"), quiet=todo["quiet"],
            reason="can_wait" if held else "owner_decides" if ask else "rest", for_briefing=ask.get("for_briefing"),
            ask_present=todo.get("done_at") is None and bool(ask.get("asked_at")), independent_ask=False,
            supervision_needs_user=(todo.get("supervision") or {}).get("state") == "needs_user",
            delivery_owner=delivery.get("unblock") == "user" and delivery.get("state") in ("pr", "merged", "off"),
        ))
    if sections:
        raise AssertionError("unfiled fixture rows")
    return dict(rows=rows, projects=case["input"].get("projects", {}))


def shared_fixtures():
    examples = runpy.run_path(str(Path(__file__).with_name("message_projection_cases.py")))
    for name, rows in [("forward", examples["forwards"]()), ("time_rule", examples["times"]())]:
        for row in rows:
            yield name, row["input"], row["expected"]
    for mode in ("go", "sdk"):
        for row in examples["clips"](mode):
            yield "input_clip", row["input"], row["expected"].encode()
    for case in load("todo-counts/todo_counts.json")["cases"]:
        yield "todo_counts", filed(case), case["expected"]["places"]
    for case in load("pref-scope/cases.json")["cases"]:
        request, expected = case["input"], case["expected"]
        yield "pref_scope", request, expected
        pref = request["preference"]
        batch = dict(enabled=request["enabled"], preferences=[pref])
        yield "pref_scope", dict(operation="resolve_all", **batch), {"items": [expected]}
        drift = []
        if case["expected_drift"]:
            drift.append(dict(expected, account_value=pref["account_value"], device_value=pref["device_value"]))
        yield "pref_scope", dict(operation="drift", **batch), {"items": drift}
    for i, ext in enumerate(EXTENSIONS):
        yield "file_types_ext", {"ext": ext}, i < 3
    for name, mime in [("typescript.ts", "text/typescript"), ("segment.ts", "video/mp2t")]:
        data = (ROOT / "spec/fixtures/file-types" / name).read_bytes()
        for n in [512, 576, len(data)]:
            yield "file_types", data[:n], mime


def replay_fixtures():
    for op in ("eligibility", "rewind_points", "branch_view"):
        for row in load(f"rewind-edit/{op}.json")["cases"]:
            yield "rewind_edit", dict(operation=op, input=row["input"]), row["expected"]
    for row in load("graph-layout/cases.json")["cases"]:
        yield "graph_layout", row["graph"], row["expected"]
    for row in load("minutes-wait/cases.json")["cases"]:
        yield "minutes_wait", {k: row.get(k) for k in ("transcription", "minutes_state", "has_minutes")}, row["expected"]
        if "hub" in row:
            published = {k: v for k, v in row["transcription"].items() if k != "gaps"}
            yield "minutes_wait", dict(hub=row["hub"]), published
    for name in ("prompt_cache", "attention"):
        for row in load(name.replace("_", "-") + "/cases.json")["cases"]:
            yield name, row["input"], row["expected"]
    for r in load("agent-bots/rows.json"):
        yield "agent_bots", dict(operation="row", computer=r["computer"], roster=r["roster"]), r["row"]
    for r in load("agent-bots/order.json"):
        yield "agent_bots", dict(operation="order", rows=r["rows"], pins=r["pins"]), dict(order=r["order"], needsYou=r["needsYou"])
    for r in load("agent-bots/chats.json"):
        yield "agent_bots", dict(operation="chats", machineId="studio", node=r["node"], mayCreate=r["mayCreate"]), r["response"]


def replay_generated(rng):
    choose = rng.choice
    stamps = ["0001-01-01T00:00:00Z", "2026-01-01T00:00:00.000000001Z", "1969-12-31T23:59:59.5Z",
              "2026-01-01T01:00:00+01:00", "9999-12-31T23:59:59Z"]
    phases = ["", "live", "final", "finishing", "failed", "new\nphase"]
    seconds = [-1, 0, 59.99999999999999, 60, 89.999, 90, 119.99999999999999, 120, 1e100]
    texts = ["", " \ufeff", "\u0085", "NO_REPLY", "Café 🦀", "`a|b`", "| a | b |---|---| c | d |",
             "plain text", "**bold**\n *list*", "&lt;ok&gt;", "<script>hidden</script>", "a" * 198 + "🦀" * 3]
    for i in range(4096):
        n = choose([1, 2, 7, 8, 16, 17, 32])
        ids = [f"s/{k}#🦀" for k in range(n)]
        rng.shuffle(ids)
        if i % 3 == 0:
            cut = rng.randrange(n)
            old = [dict(id=f"old-{k}") for k in range(n)]
            payload = dict(branch_id="b", version_index=1, items=old, feed=[dict(id="f"), dict(id="old")],
                           anchor_item_id=choose([None, "", ids[cut], f"{ids[cut]}#1", "gone"]))
            view = dict(active_items=[dict(id=key, ts=choose(stamps)) for key in ids],
                        active_feed=[dict(id="f", after_item_id=choose(ids)), dict(id="time", at=choose(stamps))],
                        selected_branch=choose([None, dict(group_id="g", branch_id="b")]), tail_branches=[],
                        branch_payloads={"b": payload})
            yield "rewind_edit", dict(operation="branch_view", input=view)
        else:
            caps = dict(send=True, rewind=choose([True, False, None]), rewind_any_point=choose([True, False]))
            session = dict(session_id=ids[0], assistant=i % 2 == 0, state=choose(["idle", "working", "offline", None]),
                           capabilities=caps, can_fork=True)
            item = dict(id="x", role=choose(["user", "assistant"]), kind=choose(["text", "image"]), text=choose(texts),
                        before_compact=i % 7 == 0, source_kind=choose([None, "", "future"]))
            yield "rewind_edit", dict(operation=choose(["eligibility", "rewind_points"]),
                                      input=dict(viewer_role="full", session=session, item=item))

        layered = i % 2 == 0
        edges = [dict(to=ids[k], **{"from": parent}) for k in range(1, n)
                 for parent in rng.sample(ids[:k], rng.randrange(1 + min(k, 3 if layered else 1)))]
        rng.shuffle(edges)
        nodes = [dict(id=key, group=choose([None, "", "g", "g", "h\n"])) for key in ids]
        rng.shuffle(nodes)
        yield "graph_layout", dict(nodes=nodes, edges=edges, layout="layered" if layered else "tree",
                                   direction=choose(["down", "right"]), folded=rng.sample(ids, rng.randrange(n)),
                                   options=dict(groupByTitle=bool(i & 2), maxLeafRows=choose([1, 2, 4])))
        tr = dict(mode=choose(["hub", "device", "", "future"]), state=choose(phases),
                  final_done=choose(seconds), end=choose(seconds))
        yield "minutes_wait", dict(hub=dict(tr, pass_started=bool(i % 2)))
        tr.update(mode="hub", state="finishing", final_done=choose(seconds + [True, "60", [], None]))
        yield "minutes_wait", dict(minutes_state="pending", has_minutes=False, transcription=tr)
        cache = dict(expires_at=choose(stamps + ["bad"]), ttl=choose(["one_hour", "five_minutes", "unreported", "future"]),
                     rewrite_tokens=choose([0, i, 2**53 + 1, 2**64 - 1]))
        price = dict(cache_read=choose([None, 0, 1.3]), cache_write=choose([None, -1, 2.5, 1e308]), cache_write_1h=5)
        yield "prompt_cache", dict(prompt_cache=cache, now=choose(stamps), price=price)

        if i % 3 == 0:
            yield "agent_bots", dict(operation="row", computer=dict(id="m", reachable=True),
                                     roster=dict(bot_id="b", name=choose(texts), needs_you=i, ask=choose(texts),
                                                 last_said=choose(texts), home_session_id="home"))
        elif i % 3 == 1:
            rows = [dict(id=k, status=choose(["needs_you", "idle", "future"]), rankTimeMs=rng.randrange(4)) for k in ids]
            yield "agent_bots", dict(operation="order", rows=rows, pins=ids[::4])
        else:
            chats = [dict(chat_id=k, title=choose(texts)) for k in ids]
            yield "agent_bots", dict(operation="chats", machineId="m", mayCreate=True, node=dict(bot_id="b", chats=chats))
        sessions = [dict(machine_id="m", session_id=k, state=choose(["idle", "needs_you", "needs_you"]),
                         space_name="x", state_since=choose(stamps), updated_at=choose(stamps)) for k in ids]
        cards = [dict(id=f"c{j}", machine_id="m", session_id=choose(ids), created_at=choose(stamps + [None]),
                      kind=choose(["permission", "elicitation", "question", "new\nkind"]), delegating=bool(j % 2),
                      answer_delivery=choose([None, "queued", ""])) for j in range(2 * n)]
        yield "attention", dict(sessions=sessions, interactions=cards, cap=choose([0, 1, 20, None, n]),
                                mutes=dict(sessions=["m/" + ids[0]], spaces=["m/x"], allowed=["m/" + k for k in ids[::3]]))


def replay_edges():
    for count in (299, 300, 301):
        nodes = [dict(id=str(i)) for i in range(count)]
        edges = [{"from": str(i - 1), "to": str(i)} for i in range(1, count)]
        yield "graph_layout", dict(nodes=nodes, edges=edges)
        yield "graph_layout", dict(nodes=nodes, edges=edges, folded=["0"], layout="layered")
        yield "graph_layout", dict(nodes=nodes, edges=edges + [{"from": "8", "to": "5"}], folded=["0"], layout="layered")
    edges = [{"from": str(i), "to": str(j)} for i in range(25) for j in range(25, 50)]
    for limit in (599, 600, 601):
        yield "graph_layout", dict(nodes=nodes[:50], edges=edges[:limit], layout="layered", folded=["1", "7", "missing"])
    for count in (0, 1, 199, 200, 201, 4096):
        chats = [dict(chat_id=str(i)) for i in range(count)]
        for suffix in ([], [dict(chat_id="0")]):
            yield "agent_bots", dict(operation="chats", machineId="m", mayCreate=False, node=dict(bot_id="b", chats=chats + suffix))
    for name, value, _ in replay_fixtures():
        raw = encode(value)
        yield name, raw[:-1]
        yield name, raw[:-1] + b',' + raw[1:]
        yield name, dict(value, expected={})
        yield name, json.dumps(value, ensure_ascii=True).encode()
        yield name, encode(dict(reversed(value.items())))


def fixtures():
    yield from replay_fixtures()
    yield from shared_fixtures()
    yield from native_fixtures()
    for domain in ("side_fold", "fold_changes", "fold_sources", "card_actions", "permission_title", "token_count"):
        for row in load(domain.replace("_", "-") + "/cases.json")["cases"]:
            yield domain, row["input"], row["expected"]
    for row in load("card-actions/leader-and-review.json")["cases"]:
        yield "card_actions", row["input"], row["expected"]
    manifest = json.loads(Path(__file__).with_name("background_fold_manifest.json").read_bytes())
    for row in load("background-fold/cases.json")["cases"]:
        expected = {k: row[k] for k in ("folds", "lock", "marked") if k in row}
        if not row["folds"] and "lock" not in row:
            expected["lock"] = manifest["additional_settled_locks"][row["name"]]
        yield "background_fold", {"items": row["items"]}, expected
    doc = load("deep-links/cases.json")
    for row in doc["build"]:
        yield "deep_links", dict(operation="build", page=row["page"]), {"path": row["path"]}
    for row in doc["links"]:
        yield (
            "deep_links",
            dict(operation="links", page=row["page"], base=row["base"]),
            {k: row[k] for k in ("app", "web")},
        )
    for row in doc["parse"] + load("deep-links/owner-paths.json")["parse"]:
        hubs = [doc["hubs"][key] for key in row.get("hubs", [])]
        expected = {k: row[k] for k in ("page", "reason") if k in row}
        yield "deep_links", dict(operation="parse", url=row["url"], hubs=hubs), expected
    for row in load("link-routing/url-classification.json")["cases"]:
        yield "link_routing", {"url": row["url"]}, row["expected"]
    names = load("model-names/names.json")
    for model, name, context in names["display"]:
        yield "model_names", dict(operation="display", id=model), dict(name=name, context=context)
    for picked, answered, result in names["same"]:
        yield "model_names", dict(operation="same", picked=picked, answered=answered), result
    for label, result in names["compact"]:
        yield "model_names", dict(operation="compact", input=label), result
    files = load("file-kinds/kinds.json")
    for row in files["kinds"]:
        for ext in row["extensions"]:
            for path in [f"a.{ext}", f"/work/Notes 2.{ext.upper()}"]:
                yield "file_kinds", {"name": path}, {k: row[k] for k in ("kind", "color")}
    for path in files["other"]:
        yield "file_kinds", {"name": path}, dict(kind="other", color=None)
    for row in load("counts/views.json")["cases"]:
        yield "counts_views", dict(given=row["given"], when=row["when"]), row["then"]
    context = load("session-search/cases.json")
    for row in context.pop("cases"):
        yield "session_search", dict(context, query=row["query"]), row["expected"]
    for row in load("session-search/web-compat.json")["cases"]:
        yield "session_search", row["input"], row["expected"]


def inventory(rng, size):
    rows, cards = [], []
    paged = rng.choice([False, True])
    for i in range(size):
        key = dict(machine_id="node" if i % 7 else "node-β", session_id=f"s{i}")
        parent = f"s{rng.randrange(size + 1)}"
        state = rng.choice(["idle", "offline", "working", "needs_you", "unread", "future"])
        row = dict(key, state=state, archived=i % 13 == 0, assistant=i % 7 == 0)
        row.update(
            rng.choice(
                [
                    {},
                    dict(parent_session_id=parent, is_subagent=True),
                    dict(parent_agent_id=parent),
                    dict(space_id="work", slot_id=str(i // 4), pane_index=i % 4, agent_introduced=True),
                    dict(asking_parent_session_id=parent, parent_agent_id="s0"),
                ]
            )
        )
        if paged:
            row.update(
                folded_under=rng.choice([parent, "", None]),
                folded_as=rng.choice(["worker", "side", None]),
                folded_side=rng.choice([None, "", "s2"]),
                children={"total": 3, "working": 1},
            )
        rows.append(row)
        if i % 3 == 0:
            cards.append(dict(key, id=f"ask-{i}", folded_under=rng.choice(["off-page", "", None])))
    rng.shuffle(rows)
    return dict(sessions=rows, interactions=cards, paged=paged)


def receipt(tool, args, text, num=0):
    call = f"call-{num}"
    return [
        dict(role="assistant", kind="tool_use", tool_name=tool, tool_input=args, tool_use_id=call),
        dict(role="user", kind="tool_result", tool_use_id=call, text=text),
    ]


def background(rng, count):
    kind = rng.choice(["patrol", "supervision", "scheduled_task", "conversation", "future"])
    items = [dict(role="user", kind="text", text="Check", source={"kind": kind}, ts="2026-01-01T00:00:00Z")]
    for i in range(count):
        tool = rng.choice(["Read", "task_review", "supervision_finish", "schedule_run_quiet", "notify_user"])
        text = rng.choice(["ok", '{"visibility":"silent"}', '{"quiet":true}', '{"ok":true,"ok":false}'])
        use, result = receipt(tool, {}, text, i)
        items.append(use)
        if rng.randrange(6):
            items.append(dict(result, is_error=not rng.randrange(8)))
    items.append(dict(role="assistant", kind="text", text=rng.choice(["", "Done", "🦀", "No content."])))
    return {"items": [dict(row, id=f"r{i}", seq=i) for i, row in enumerate(items, 1)]}


def view(n):
    return dict(epoch="one", rev=2, as_of=3, build="test", counts={"a": {"n": n}, "β": {"n": 1}}, totals={"a": 0})


def counts(rng, size):
    kept = [dict(hub=f"h{i // 4}", manager=f"m{i % 4}", view=view(i)) for i in reversed(range(size))]
    event = rng.choice(
        [
            "arrived",
            "arrived",
            "arrivedEmpty",
            "wentOffline",
            "leftRoster",
            "unavailable",
            "restarted",
            "signedOut",
            "unsupported",
            "unknown",
        ]
    )
    when = dict(event=event, hub="h0")
    if event not in ("restarted", "signedOut", "unsupported"):
        when["manager"] = "m1"
    if event == "arrived":
        when["view"] = dict(view(7), epoch=rng.choice(["one", "two"]), rev=rng.randrange(5))
    return dict(given={"kept": kept}, when=when)


def changes(rng, path, size):
    def lines():
        return "".join(rng.choices(["a\n", "b\r\n", "🦀\n", "\n", "β", "c"], k=size))

    edits = [dict(old_string=lines(), new_string=lines()) for _ in range(3)]
    items = receipt("MultiEdit", dict(path=path, edits=edits), "ok")
    items += receipt("Edit", dict(path=path, diff="@@\n-old\n+new\n"), "ok", 1)
    if rng.randrange(5) == 0:
        items.append(dict(items[1], is_error=True))
    return {"items": items}


def sources(rng, text):
    urls = [f"https://example.org/{n}" for n in range(12)]
    rng.shuffle(urls)
    links = [dict(url=url, title=text + url[-1]) for url in urls]
    body = "Links: " + encode(links).decode()
    items = receipt("WebFetch", {"url": urls[-1]}, "ok")
    items += receipt("WebSearch", {}, body[: rng.randrange(len(body) + 1)], 1)
    items += receipt("WebSearch", {}, f"{text}  {urls[-1]}\n", 2)
    items.append(dict(items[-1], is_error=True))
    return {"items": items}


def generated(rng):
    models = [r[0] for r in load("model-names/names.json")["display"]]
    suffixes = [e for row in load("file-kinds/kinds.json")["kinds"] for e in row["extensions"]]
    urls = [r["url"] for r in load("link-routing/url-classification.json")["cases"]]
    hubs = list(load("deep-links/cases.json")["hubs"].values())
    for i in range(1024):
        text = "".join(
            rng.choices(["x", "_", "a", "-", " ", "\t", "\n", "β", "İ", "ß", "ΟΣ", "K", "🦀", "\0"], k=i % 29)
        )
        path = rng.choice(["./", "../", "a//b/", "x/y/../", "/", "", "a/./"]) + text + ".md"
        yield "side_fold", inventory(rng, rng.randrange(1, 24))
        yield "background_fold", background(rng, rng.randrange(1, 12))
        yield "fold_changes", changes(rng, path, rng.randrange(25))
        yield "fold_sources", sources(rng, text)
        base = rng.choice(
            [
                "persona://open/persona/",
                "https://hub.example.com/s/m/",
                "persona://open/settings/sources@a/",
                "persona://open/todos/",
                "persona://open/?route=%2Fpersona%2F",
                "https://example.org/",
            ]
        )
        part = rng.choice(["a%2Fb", "a+b", "%", "%252e%252e", "%EF%BB%BF", "%00", "%ff", "id", text])
        query = rng.choice(
            ["?at=a%23b", "?manager=a&manager=b", "?text=one+two&text=3", "?hub=x&hub=y", "", "#fragment"]
        )
        yield "deep_links", dict(operation="parse", url=base + part + query, hubs=hubs, desktop=bool(i % 2))
        yield "link_routing", {"url": rng.choice(urls) + rng.choice([text, f"/{i}", "/%2f", "#%", "?x=%"])}
        model = rng.choice(models) + rng.choice([text, " AND SAVED AS " + text, "@[2M]", "-" + text, "/"])
        yield "model_names", dict(operation="display", id=model)
        yield "model_names", dict(operation="same", picked=model, answered=rng.choice(models))
        yield "model_names", dict(operation="compact", input=model)
        ext = rng.choice(suffixes)
        yield (
            "file_kinds",
            {"name": rng.choice(["", "dir/", "C:\\dir\\"]) + text + "." + rng.choice([ext, ext.upper(), text, "mK"])},
        )
        interaction = dict(
            kind=rng.choice(["question", "permission", "screen", "plan"]),
            can_cancel=bool(i % 2),
            requires_review=bool(i % 3),
            dialog={"detail": "Bash command" + text},
        )
        yield "card_actions", dict(shape="interaction", interaction=interaction)
        yield (
            "permission_title",
            dict(tool_name=rng.choice(["", "todo_create", text]), command="ol PATCH /todos/" + text),
        )
        yield "counts_views", counts(rng, i % 17)
        yield "token_count", dict(tokens=rng.randrange(-(2**63), 2**63), rounding=rng.choice(["decimal", "binary64"]))
        yield (
            "session_search",
            dict(
                query=["model:alpha", "lite", "model", "4", "preview"][i % 5],
                now="2026-01-01T00:00:00Z",
                machines=[],
                interactions=[],
                pins=dict(sessions=[], spaces=[]),
                sessions=[dict(machine_id="m", session_id="s", state="idle", model=model)],
            ),
        )


def edges(rng):
    doc = load("deep-links/cases.json")
    for case in doc["parse"]:
        yield (
            "deep_links",
            dict(operation="parse", url=case["url"], hubs=[doc["hubs"][k] for k in case["hubs"]], desktop=True),
        )
    for hubs in [[doc["hubs"]["home"]] * 2, [dict(id=" ", addresses=[])], [dict(id="a\0", addresses=[])]]:
        yield "deep_links", dict(operation="parse", url="persona://open/persona", hubs=hubs)
    for scheme in ["JaVaScRiPt", "DATA", "File", "Vbscript", "peRsoNa"]:
        yield (
            "deep_links",
            dict(operation="parse", url=scheme + "://OPEN/persona?at=zero&at=%2B", hubs=[], desktop=True),
        )
    for depth in range(11):
        for tail in ["2e", "5c", "2F..", "25", "00", "ff", "20"]:
            url = "persona://open/persona/%" + "25" * depth + tail
            yield "deep_links", dict(operation="parse", url=url, hubs=[], desktop=True)
    for n in [8191, 8192, 8193, 32769]:
        yield "deep_links", dict(operation="parse", url="persona://open/persona?text=" + "x" * n, hubs=[], desktop=True)
        prefix = "https://example.org/"
        yield "link_routing", dict(url=prefix + "x" * (n - len(prefix)))
    for n in [15, 16, 17, 65536]:
        yield "file_kinds", dict(name="a." + "K" * n)
        yield "model_names", dict(operation="compact", input="Σ" * n + " AND SAVED AS name")
    for n in [29999, 30000, 30001, 2999, 3000, 3001]:
        a, b = ("a\n" * 30000, "a\n" * n) if n > 10000 else ("=\n" + "a\n" * 3000, "=\n" + "b\n" * n)
        yield "fold_changes", {"items": receipt("Edit", dict(path="x", old_string=a, new_string=b), "ok")}
    for width in [199, 200, 201, 8192]:
        url = "https://example.org/"
        items = [item for i in range(10) for item in receipt("WebFetch", dict(url=url + str(i)), "ok", i)]
        items.extend(receipt("WebSearch", {}, "🦀" * width + "  " + url + "1", 10))
        yield "fold_sources", {"items": items}
    yield "side_fold", inventory(rng, 4096)
    chain = [
        dict(machine_id="m", session_id=f"s{i}", state="working", parent_agent_id=f"s{i - 1}") for i in range(4096)
    ]
    yield "side_fold", dict(sessions=chain, interactions=[dict(id="card", machine_id="m", session_id="s4095")])
    yield "side_fold", dict(sessions=[dict(machine_id="m", session_id="s", state="idle")] * 2, interactions=[])
    yield "side_fold", dict(sessions=[dict(machine_id="node/β", session_id="s", state="idle")], interactions=[])
    yield "background_fold", background(rng, 2048)
    opener = background(rng, 0)["items"][0]
    for repeated in [0, 1]:
        pair = receipt("Read", {}, "ok")
        rows = [opener, *pair, pair[repeated]]
        yield "background_fold", {"items": [dict(row, id=f"i{i}", seq=i) for i, row in enumerate(rows, 1)]}
    for domain in ["fold_changes", "fold_sources"]:
        yield domain, {"items": [{"kind": "tool_use", "tool_use_id": 5}]}
        yield domain, {"items": [["tool_result", "call-1"]]}
    for width in [8192, 65536]:
        yield (
            "counts_views",
            dict(
                given={"kept": [dict(hub="h", manager="m" * width, view=view(1))]},
                when=dict(event="restarted", hub="h"),
            ),
        )
        yield "file_kinds", dict(name="🦀" * width + ".mK")
        yield "model_names", dict(operation="display", id="x" * width + " AND SAVED AS y")
    for n in [10000, 10001]:
        items = background(rng, 0)["items"][:1]
        items.extend(dict(role="assistant", kind="thinking", id=f"i{i}", seq=i) for i in range(2, n + 1))
        yield "background_fold", {"items": items}
    for n in [16383, 16384, 16385]:
        raw = encode(view(1))
        raw = raw[:-1] + b" " * (n - len(raw)) + b"}"
        yield (
            "counts_views",
            b'{"given":{"kept":[]},"when":{"event":"arrived","hub":"h","manager":"m","view":' + raw + b"}}",
        )
    for key in [b'"a"', b'"\\u0061"', b'"b"', b'"\\u03b2"']:
        request = encode(dict(given={"kept": []}, when=dict(event="arrived", hub="h", manager="m", view=view(1))))
        yield "counts_views", request.replace(b'"a":{"n":1}', key + b':{"n":2},"a":{"n":1}')
        yield "counts_views", request.replace(b'"a":', key + b":")
    for n in [0, 1, 8, 16, 32, 64]:
        yield "counts_views", counts(rng, n)
    yield "counts_views", counts(rng, 1024)
    rows = [dict(hub="h", manager=m, view=view(2**64 - 1)) for m in ["a", "b"]]
    yield "counts_views", dict(given={"kept": rows}, when=dict(event="restarted", hub="h"))
    for n in [-(2**63) - 1, -(2**63), -1005, 1005, 2**63 - 1, 2**63]:
        for rounding in ["decimal", "binary64"]:
            yield "token_count", dict(tokens=n, rounding=rounding)


def prompt(launches, threshold, snooze, flags, now, event):
    state = dict(launches=launches, threshold=threshold, snoozedUntil=snooze,
                 done=bool(flags & 1), pillHidden=bool(flags & 2), welcomed=bool(flags & 4))
    return dict(state=state, now=now, event=event)


EVENTS = [None, "launch", "later", "hidePill", "onboarded", "star"]
READERS = ["session", "apple_usage", "android_usage"]
NOW = "2026-12-01T12:00:00Z"


def native_generated(rng):
    replies = [r["input"]["text"] for r in load("reply-language/cases.json")["cases"]]
    messages = [r["input"]["text"] for r in load("injected/cases.json")["cases"]]
    aliases = ["knowledge", "kb", "schedules", "routines", "overview", "home", "resources", "machines",
               "devices", "token_usage", "todo", "todos", "review_center", "review-center", "extension:bad"]
    kinds = list(load("agent-names/names.json")["names"]) + ["OpenAI", "Pi.Web", "Codex_CLI", "Claude Code",
                                                           "OMP", "Trae Agent", "Trae · local", "Cursor-Agent", ""]
    dates = [None, "", "bad", NOW, "2026-12-01T12:00:00.000000001Z", "2026-12-01T07:00:00-05:00",
             "2026-11-28T12:00:00Z", "2026-11-28T11:59:59.999999999Z", "2026-12-02T00:00:00Z"]
    for i in range(4096):
        text = "".join(rng.choices(["x", "_", "'", "’", " ", "\n", "\u3000", "β", "İ", "ß", "K", "🦀", "\0",
                                    "日", "ａ", "ア", "9", "@", ".", "`", "<a>", "](url)", "THE", "you"], k=i % 41))
        paragraph = rng.choice(replies)
        yield "reply_language", dict(text=paragraph + text + rng.choice(replies), full_size=rng.choice([0, 77]))
        # Vary density, transparency and the number of repeated colors independently.
        palette = [rng.randbytes(3) + bytes([rng.choice((200, 201, 255))]) for _ in range(11)]
        yield "look_colors", b"".join(rng.choices(palette, k=rng.randrange(1, 600)))
        keys = aliases + [text, " \ufeffkb ", "p:a/" + text] + [f"p:ext/{k}" for k in range(12)]
        groups = [dict(id=k, title=rng.choice([text, "", None, k])) for k in ["g", "u:1", "g", "", "other"]]
        catalog = [dict(k=k, group=rng.choice(groups + [None]), top=rng.randrange(6) == 0)
                   for k in rng.choices(keys, k=i % 42)]
        pages = dict(order=rng.choices(keys, k=i % 19), shown=rng.sample(keys, 5), hidden=rng.sample(keys, 3),
                     groups=rng.sample(groups, i % 6), removed=rng.choice([[], ["g"], ["u:1"], None]),
                     assign={k: rng.choice(groups)["id"] for k in rng.sample(keys, 7)})
        record = dict(pages=pages, sidebar_enabled=rng.sample(keys, 20), sidebar_omitted=rng.sample(keys, 3))
        yield "navigation", dict(catalog=catalog, record=record)
        yield "navigation", dict(pages=dict(pages, future={"value": text}))
        accounts = [dict(id=f"a{n}", stale=rng.choice([None, False, True]), stale_at=rng.choice(dates),
                         sampled_at=rng.choice(dates), hide_stale_windows=rng.choice([True, False, None]),
                         windows=[dict(resets_at=rng.choice(dates)) for _ in range(n % 9)], extra=text)
                    for n in range(i % 12 + 1)]
        yield "usage_windows", dict(now=NOW, accounts=accounts) if i % 4 else dict(now=NOW, account=accounts[0])
        reader = rng.choice(READERS)
        names = rng.choices(kinds, k=i % 20) + [text, text + rng.choice(kinds)]
        yield "agent_names", dict(reader=reader, kinds=names)
        yield "agent_names", dict(reader=reader, kind=rng.choice(names), label=text if reader == "session" else None)
        item = rng.choice(messages)
        source = rng.choice(["", '<persona-context kind="message-source">{"kind":"task"}</persona-context>',
                             '<persona-context kind="message-source">{"kind":"x","Author":"user"}</persona-context>',
                             "<persona-context>" + text + "</persona-context>"])
        yield "injected", dict(text=source + item + text if i % 3 else text + item)
        yield "star_prompt", prompt(rng.randrange(2**31), rng.randrange(2**31), rng.choice([None, i]),
                                    i % 8, rng.randrange(2**63), rng.choice(EVENTS))


def native_edges():
    for n, suffix, marked in product(range(8187, 8196), ["界", "🦀", "İ", "A"], [0, 1]):
        yield "reply_language", dict(text="the I can " + " " * (n - 10) + suffix + "\n…（已截断", full_size=marked)
    for start, separator, end in product(
        ["İ", "I", "we", "Ｉ", "t", "th", "thank", "tHanK", ""],
        ["", " `a` ", "`", "<b>", " ](x)", "'", "’", "9", "４", "＿", "_", "./", "々", "\r\n"],
        ["s", "he", "e", "you", "中", "ｚ", "12"],
    ):
        yield "reply_language", dict(text="the xyz xyz " + start + separator + end)
    for n in [1, 49, 50, 51, 255, 256, 257, 1024**2, 1024**2 + 1]:
        yield "look_colors", bytes([200, 20, 21, 201]) * n
    for r, g, b, alpha in product([89, 90, 91, 200, 255], [0, 63, 64, 89, 140, 200], [0, 62, 63, 64, 201], [200, 201]):
        for pixel in ((r, g, b), (g, b, r), (b, r, g)):
            yield "look_colors", bytes((*pixel, alpha)) * 50 + bytes([240, 31, 32, 255]) * 50
    for size in [0, 1, 2, 3, 4, 5, 4 * 1024**2 - 1, 4 * 1024**2 + 1]:
        yield "look_colors", bytes(size)
    for items in [r'"knowledge":"a","kb":""', r'"kb":"","knowledge":"a"',
                  r'"kb":"a","kb":"b"', r'"devices":"a","resources":"b"']:
        yield "navigation", ('{"pages":{"assign":{' + items + '},"x":1.200e+99}}').encode()
    for n in [0, 1, 3, 4, 8, 16, 255, 4096]:
        keys = [f"p:ext/{i}" for i in range(n)]
        yield "navigation", dict(catalog=[dict(k=k, group={"id": "x"}) for k in keys], record=dict(
            sidebar_enabled=keys, pages=dict(order=keys[::2][::-1], shown=keys[:4], hidden=keys[1:3])))
        yield "agent_names", dict(kinds=["Claude_Code"] * n)
    for reader, base, separator in product(READERS, ["pi", "trae", "TRAEX", "omp", "ClaudeCode", "İ", "UNKNOWN"],
                                            ["", "\u0085", "\ufeff", "·", "\u200b", "-", "_", ".", "\u2028", " " * 4096]):
        yield "agent_names", dict(reader=reader, kinds=[separator + base + separator, separator.join(base)])
    for bad in [b'{"now":"2026-12-01T12:00:00Z","accounts":[],"account":{}}',
                b'{"now":"2026-12-01T12:00:00Z","accounts":[{"id":"x","stale":0}]}',
                b'{"now":"2026-12-01T12:00:00Z","accounts":[{"id":"x","windows":[[]]}]}']:
        yield "usage_windows", bad
    for n in [65535, 65536, 65537]:
        yield "injected", dict(text="x" * n)
    for title, machine, body in product(["", "task", "a」做完了（ｘ", "」" * 1024],
                                        ["", "（）", "（x」y）", "（x」在等用户（y）", "（x）junk"],
                                        ["", "这是 Persona 的任务通知"]):
        yield "injected", dict(text=f"🔔 任务「{title}」做完了{machine}\n{body}")
    for event, launches, threshold, now, flags in product(EVENTS, [0, 19, 20, 2**31 - 2, 2**31 - 1],
                                                        [0, 1, 20, 2**30, 2**31 - 1],
                                                        [0, 1, 2**63 - 1 - 259200000, 2**63 - 259200000], range(8)):
        yield "star_prompt", prompt(launches, threshold, 1, flags, now, event)
    for domain, value, limit in [("star_prompt", prompt(19, 20, None, 0, 0, None), 4096),
                                 ("injected", {"text": "ok"}, 512 * 1024)]:
        for n in [limit - 1, limit, limit + 1]:
            yield domain, encode(value).ljust(n)


def shared_generated(rng):
    snapshots = [row["input"]["preference"] for row in load("pref-scope/cases.json")["cases"][:4]]
    tags = ["<persona-context>", "<persona-context/>", "</persona-context >", "< / Persona-context >",
            "<persona-contextual>", "&lt;persona-context>", "&amp;", "&quot;", "&#x1f980;", "&#0;", "&", "<", "🦀", "\n"]
    for i in range(4096):
        text = "".join(rng.choices(tags, k=i % 32))
        link = rng.choice(["persona://session/a/s", "persona://session/a/b?at=%2B", "", "persona://session/a/%xx"])
        prefix = f'<persona-context kind="forward" url="{link}" title="{text}" msg="a">{text}</persona-context>'
        yield "forward", dict(operation="read", message=prefix * (i % 5 + 1) + text)
        blocks = [dict(msg=str(j), title=text, url=link, attributes={"x": text}, text=text) for j in range(i % 7 + 1)]
        yield "forward", dict(operation="write", blocks=blocks, chat_order=["2", "1", "2"], note=text)
        calendar = rng.choice([dict(source="timestamps"), dict(source="offset", minutes=rng.randint(-1439, 1439)),
                               dict(source="local", at=[2026, 12, 1], now=[2026, 12, 2])])
        at = (f"2026-12-0{1 + i % 2}T{rng.randrange(24):02}:{rng.randrange(60):02}:15."
              f"{rng.randrange(10**11):011}" + rng.choice(["Z", "z", "+05:30", "-12:00"]))
        yield "time_rule", dict(at=at, now=NOW, calendar=calendar)
        # Duplicate properties, escaped keys, binary64 retry and the two string passes.
        number = rng.choice(["-0", "1e21", "1e-7", "1e1000", "0.500", "9007199254740993", str(i)])
        fields = [f'"{k}":{number}' for k in rng.choices(["00", "2", "b", "10", "a", r"\u0061", r"\ud800"], k=5)]
        fields.append('"rows":' + json.dumps([text, "\u2028\u2029", "x" * (i % 512)], ensure_ascii=i % 2 == 0))
        if i % 16 == 0:
            fields.extend(['"a":"' + "🦀" * 4000 + '"', '"pad":"' + "b" * 16384 + '"'])
        for mode in ["go", "sdk"]:
            yield "input_clip", dict(encoding=mode, json="{" + ",".join(fields) + "}")
        rows = [dict(id=str(j), part_of=str(rng.randrange(i % 24 + 1)), section=rng.choice(SECTIONS),
                     closed=rng.random() < .25, quiet=rng.random() < .25, project=rng.choice(["a", "b", "𐀀", "\ue000", ""]),
                     reason=rng.choice(["can_wait", "rest", "future"]), ask_present=True) for j in range(i % 24 + 1)]
        rng.shuffle(rows)
        request = dict(rows=rows, projects={"a": "Work"})
        yield "todo_counts", request if i % 2 else dict(managers=[dict(request, manager=k, reader=k)
                                                                 for k in ["hub", "apple_fallback"]])
        prefs = rng.sample(snapshots, i % 4 + 1)
        yield "pref_scope", dict(operation=rng.choice(["drift", "resolve_all"]), enabled=i % 3 != 0, preferences=prefs)
        ext = EXTENSIONS[i % 3] if i % 4 == 0 else rng.choice(EXTENSIONS) if i % 2 else text
        yield "file_types_ext", dict(ext=ext)
        yield "file_types", rng.randbytes(i % 577) if i % 2 else text.encode()[:i % 200]


def shared_edges():
    for n in range(32):
        yield "forward", dict(operation="budget", count=n)
        if n:
            limit = min(20_000, 60_000 // n)
            for width in (limit - 1, limit, limit + 1):
                blocks = [dict(title="q", url="", msg="a", text="🦀" * width)] * n
                yield "forward", dict(operation="write", blocks=blocks, cut_note="cut <persona-context>")
    for depth in (1, 2, 128, 1024):
        for delta in (-1, 0, 1):
            message = "<persona-context>" * depth + "abc" + "</persona-context>" * (depth + delta)
            yield "forward", dict(operation="read", message=message + "tail")
    for at in ("0000-01-01T00:00:00Z", "9999-12-31T23:59:59Z", "1900-02-29T00:00:00Z", NOW):
        for minutes in [-1440, -1439, 0, 1439, 1440]:
            yield "time_rule", dict(at=at, now=NOW, calendar=dict(source="offset", minutes=minutes))
    for width in [24574, 24575, 24576, 24577, 24578, 24581, 24582, 65536]:
        for char in ["a", "é", "🦀", "\u2028"]:
            n, extra = divmod(width - 8, len(char.encode()))
            doc = '{"k":"' + char * n + "x" * extra + '"}'
            for mode in ["go", "sdk"]:
                yield "input_clip", dict(encoding=mode, json=doc)
    for width in [9, 10, 99, 100, 999, 1000, 4096]:
        docs = [dict(rows=[[i, str(i), "v" * 32] for i in range(width)], zz_persona_clipped=1),
                {str(i): "x" * 63 for i in range(width)}]
        for doc, mode in product(docs, ["go", "sdk"]):
            yield "input_clip", dict(encoding=mode, json=encode(doc).decode())
    for mode in ["go", "sdk"]:
        for raw in ['{"a":' + '[' * 15000 + '0' + ']' * 15000 + '}', '{"a":1e999,"a":2,"b":-0.0}',
                    r'{"\ud800":1,"\ud801":2,"\ufffd":3}', '{', '[]', 'null', 'true']:
            yield "input_clip", dict(encoding=mode, json=raw.ljust(24577))
    for raw in [b'{"rows":[],"rows":[]}', b'{"rows":[],"managers":[]}', b'{"rows":[],"manager":null}',
                b'{"rows":[],"projects":{"x":"x","\\u0078":"y"}}', b'{"managers":[{"rows":[]}]}']:
        yield "todo_counts", raw
    for n in [1, 4, 5, 64, 65]:
        prefs = [{"key": str(i)} for i in range(n)]
        for enabled in [True, False]:
            yield "pref_scope", dict(operation="drift", enabled=enabled, preferences=prefs + prefs[:1])
    for n in [65535, 65536, 65537]:
        yield "pref_scope", b'{"operation":"drift","preferences":[]}'.ljust(n)
    for size, offset in [(188, 0), (192, 4)]:
        for n in [offset + size, offset + size + 1, 512, 576, 577, 65535, 65536, 65537]:
            data = bytearray(n)
            for pos in range(offset, n, size):
                data[pos] = 0x47
            yield "file_types", bytes(data)
            for pos in range(offset, n, size):
                data[pos] = 0
                yield "file_types", bytes(data)
                data[pos] = 0x47


def invalid_requests(name):
    if name == "file_types":
        # Even an empty non-null sample is a valid probe.
        return [bytes(65537)]
    if name == "look_colors":
        # Any multiple of four within budget is valid pixel data, even b"null".
        return [b"", b"\xff", b"[]", b"123", bytes(5)]
    return [b"", b"\xff", b"null", b"[]", b"{", b'{"expected":1}', b"{}\x00", b"{}{}"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    args = parser.parse_args()
    if args.baseline.samefile(args.candidate) or args.baseline.read_bytes() == args.candidate.read_bytes():
        parser.error("expected two different builds")
    before, after = projectors(args.baseline), projectors(args.candidate)
    original, samples, empty, refusals = Counter(), Counter(), Counter(), Counter()

    def compare(name, value):
        raw = value if isinstance(value, bytes) else encode(value)
        a, b = before[name](raw), after[name](raw)
        samples[name] += 1
        if a != b:
            raise AssertionError(f"{name} #{samples[name]}: unequal bytes ({len(a)} vs {len(b)})")
        if not a:
            empty[name] += 1
        elif name == "deep_links" and json.loads(a).get("reason"):
            refusals[name] += 1
        elif name == "link_routing" and a == b'"invalid"':
            refusals[name] += 1
        return a

    for name, value, expected in fixtures():
        result = compare(name, value)
        # Clipped arguments have a per-encoder byte contract, not just JSON equivalence.
        if (result if isinstance(expected, bytes) else json.loads(result)) != expected:
            raise AssertionError(f"{name}: fixture #{original[name] + 1} differs from specification")
        original[name] += 1
    if original != FIXTURES:
        raise AssertionError(original)
    # Separate stream: changing the snapshot corpus must not perturb earlier seeds.
    for name, value in replay_generated(random.Random(REPLAY_SEED)):
        if not compare(name, value):
            raise AssertionError(f"{name}: rejected generated snapshot #{samples[name]}")
    for name, value in replay_edges():
        compare(name, value)
    matched = Counter()
    for name, value in shared_generated(random.Random(SHARED_SEED)):
        result = compare(name, value)
        if not result:
            raise AssertionError(f"{name}: rejected generated request #{samples[name]}")
        if result not in (b'""', b'false', b'null'):
            matched[name] += 1
    for name in SHARED:
        if matched[name] < 800:
            raise AssertionError(f"{name}: too few positive generated results ({matched[name]})")
    for name, value in shared_edges():
        compare(name, value)
    for name, value in native_generated(random.Random(NATIVE_SEED)):
        result = compare(name, value)
        if result and result not in (b"null", b'"#787878"'):
            matched[name] += 1
    for name in NATIVE:
        if matched[name] < 800:
            raise AssertionError(f"{name}: too few positive generated results ({matched[name]})")
    for name, value in native_edges():
        compare(name, value)
    rng = random.Random(SEED)
    for batch in (generated(rng), edges(rng)):
        for name, value in batch:
            compare(name, value)
    # An empty object alone is a valid permission-title request. Trailing NUL is not.
    if compare("permission_title", b"{}") != b'{"key":""}':
        raise AssertionError("missing empty title")
    print("domain,fixtures,comparisons,empty_buffers,refused_urls")
    for name in FIXTURES:
        for raw in invalid_requests(name):
            if compare(name, raw):
                raise AssertionError(f"{name}: accepted invalid request")
        if samples[name] - original[name] - empty[name] < 800:
            raise AssertionError(f"{name}: too few successful generated inputs")
        print(name, original[name], samples[name], empty[name], refusals[name], sep=",")
    print(
        f"seed={SEED} native_seed={NATIVE_SEED} shared_seed={SHARED_SEED} replay_seed={REPLAY_SEED} "
        f"fixtures={original.total()} comparisons={samples.total()} "
        f"empty={empty.total()} refused_urls={refusals.total()} mismatches=0"
    )


if __name__ == "__main__":
    main()
