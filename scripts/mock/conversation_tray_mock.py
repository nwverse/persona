"""A conversation's tray as the manager sorts it (#25810), and the tasks the iPhone's Parked and Persona reviewing entries
list (#27118), a domain of scripts/mock/mock_domains.py.

MOCK_TRAY_TASKS=1 adds to the to-do conversation (ASK1) a task that waits on someone (`wait`, Parked), one waiting for
its supervisor's review for two hours (`pending_review`, Persona reviewing: no longer Needs You after an hour), and a
step nobody started under "补齐网络层的单元测试" (`part_of`). MOCK_TRAY=1 also makes ASK1's feed answer carry `tray`:
In progress as the manager sorts it, the open tasks but those two (a task nobody started not counted), the step folded
under its parent (`root`), and `n` one per group with a counted row. Without MOCK_TRAY the feed answers as an older
hub does, with no tray. Use with MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MAIN_OTHER=1 and `-openAssistant server/<ASK1>`.
"""
import os

HELP = ("MOCK_TRAY_TASKS=1  a waiting task, one under its supervisor's review and a step in the to-do conversation "
        "(#27118); MOCK_TRAY=1 also its tray in the feed answer, as the manager sorts it (#25810)")
TASKS = os.environ.get("MOCK_TRAY_TASKS") == "1" or os.environ.get("MOCK_TRAY") == "1"
TRAY = os.environ.get("MOCK_TRAY") == "1"
PARKED, REVIEW, STEP = "todo_tray_parked", "todo_tray_review", "todo_tray_step"
PARENT = "todo_task_tests"


def tasks(hub):
    """The three tasks, as the hub lists them."""
    conv = hub.ASK1
    return [
        {"id": PARKED, "title": "换新的应用图标", "origin": conv, "created_at": hub.ago(hours=6), "updated_at": hub.ago(hours=5),
         "agents": [], "wait": {"kind": "person_reply", "waiting_on": "设计组", "reason": "等设计组定新图标", "since": hub.ago(hours=5)}},
        {"id": REVIEW, "title": "整理崩溃日志", "origin": conv, "created_at": hub.ago(hours=4), "updated_at": hub.ago(hours=2),
         "agents": [], "supervision": {"state": "pending_review", "pending_since": hub.ago(hours=2), "supervisor": conv}},
        {"id": STEP, "title": "给重试逻辑补测试", "origin": conv, "part_of": PARENT, "created_at": hub.ago(hours=1),
         "updated_at": hub.ago(hours=1), "agents": []},
    ]


def tray(hub, conv):
    """ASK1's tray: In progress lists every open task but the waiting and the reviewed one (the app shows the ones it
    files there, in this order), a task nobody started not counted, the step under its parent; n one per group with a
    counted row."""
    rows, counted = [], set()
    for t in hub.TODOS:
        if t.get("done_at") or t.get("cancelled_at") or t["id"] in (PARKED, REVIEW):
            continue
        root = t.get("part_of") or t["id"]
        row = {"key": "task:" + t["id"]}
        if t.get("part_of"):
            row["root"] = "task:" + root
        if not t.get("agents"):
            row["uncounted"] = True
        else:
            counted.add(root)
        rows.append(row)
    rows.sort(key=lambda r: (r.get("root", r["key"]), "root" in r))  # a step right under its parent
    return {"epoch": "mock-tray", "rev": 1, "as_of": 0, "entries": {"running": {"n": len(counted), "rows": rows}}}


def register(d):
    d.help(HELP)
    if not TASKS:
        return

    def add():
        ids = {PARKED, REVIEW, STEP}
        d.hub.TODOS[:] = [t for t in d.hub.TODOS if t["id"] not in ids] + tasks(d.hub)

    add()
    d.on_reset(add)
    if not TRAY:
        return

    def feed(h, req):
        conv = req.match.group(1)
        if conv != d.hub.ASK1:
            return False
        items = d.hub.TASK_FEED.get(conv, [])
        plans = {i["ref"]: d.hub.suggested_plan(d.hub.TASK_PLANS[i["ref"]]) for i in items
                 if i["kind"] == "plan" and i["ref"] in d.hub.TASK_PLANS}
        h.send_json({"items": items, "plans": plans, "tray": tray(d.hub, conv)})

    d.route("GET", r"/api/v1/assistant/conversations/([^/]+)/feed", feed)
