"""Opt-in byte comparison of two trusted host libraries through the existing C ABI. No generated goldens."""

import argparse
import ctypes as c
import json
import random
from collections import Counter
from pathlib import Path


ROOT = Path(__file__).resolve().parents[3]
SEED = 52526
FIXTURES = {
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


def fixtures():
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
        if json.loads(compare(name, value)) != expected:
            raise AssertionError(f"{name}: fixture #{original[name] + 1} differs from specification")
        original[name] += 1
    if original != FIXTURES:
        raise AssertionError(original)
    rng = random.Random(SEED)
    for batch in (generated(rng), edges(rng)):
        for name, value in batch:
            compare(name, value)
    # An empty object alone is a valid permission-title request. Trailing NUL is not.
    if compare("permission_title", b"{}") != b'{"key":""}':
        raise AssertionError("missing empty title")
    print("domain,fixtures,comparisons,empty_buffers,refused_urls")
    for name in FIXTURES:
        for raw in [b"", b"\xff", b"null", b"[]", b"{", b'{"expected":1}', b"{}\x00", b"{}{}"]:
            if compare(name, raw):
                raise AssertionError(f"{name}: accepted invalid request")
        if samples[name] - original[name] - empty[name] < 800:
            raise AssertionError(f"{name}: too few successful generated inputs")
        print(name, original[name], samples[name], empty[name], refusals[name], sep=",")
    print(
        f"seed={SEED} fixtures={original.total()} comparisons={samples.total()} empty={empty.total()} "
        f"refused_urls={refusals.total()} mismatches=0"
    )


if __name__ == "__main__":
    main()
