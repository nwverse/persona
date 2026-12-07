"""Personal To-dos for the clients' Personal To-dos pages (#24892), MOCK_PERSONAL_TODOS=1: the module's routes
(GET / POST /api/v1/modules/personal-todos/items, GET / PATCH /items/{id}, GET /calendar) over a few made-up items
around today, one done, one a task with a personal schedule, one without a date, and the hello's `modules` and
`module.personal-todos`. With MOCK_CORE_TASKS=1 the clients show Personal To-dos beside Tasks. Edits change the items
until /mock/reset."""
import copy
import os
from datetime import datetime, timedelta, timezone

MODE = os.environ.get("MOCK_PERSONAL_TODOS", "")
PREFIX = r"/api/v1/modules/personal-todos"


def _stamp(at):
    return at.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _items():
    """The items, dated from today in this machine's time zone (the simulator's and the browser's)."""
    now = datetime.now().astimezone()
    today = now.replace(hour=0, minute=0, second=0, microsecond=0)

    def at(days, hour, minute=0):
        return _stamp(today + timedelta(days=days, hours=hour, minutes=minute))

    def day(days):
        return (today + timedelta(days=days)).strftime("%Y-%m-%d")

    rows = [
        ("todo_pt_dentist", "Dentist appointment", {"due_at": at(0, 9, 30), "remind_at": at(0, 9)}),
        ("todo_pt_groceries", "Buy groceries for the weekend", {"due_at": at(0, 18)}),
        ("todo_pt_rent", "Pay the rent", {"due_date": day(1), "priority": "high"}),
        ("todo_pt_call", "Call Mum", {"due_at": at(2, 20)}),
        ("todo_pt_passport", "Renew the passport", {"due_date": day(5)}),
        ("todo_pt_flowers", "Water the plants", {"due_date": day(-1), "done_at": at(-1, 10)}),
        ("todo_pt_report", "Weekly report", {"due_at": at(3, 15), "schedule_only": True}),
        ("todo_pt_books", "Return the library books", {}),
    ]
    out = []
    for i, (tid, title, extra) in enumerate(rows):
        item = {"id": tid, "title": title, "created_at": _stamp(now - timedelta(days=3, hours=i)),
                "updated_at": _stamp(now - timedelta(hours=i))}
        item.update(extra)
        out.append(item)
    return out


def _calendar_day(item):
    if item.get("due_date"):
        return item["due_date"]
    if item.get("due_at"):
        at = datetime.strptime(item["due_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
        return at.astimezone().strftime("%Y-%m-%d")
    return None


def register(d):
    d.help("MOCK_PERSONAL_TODOS=1  Personal To-dos module routes and items around today (#24892); with MOCK_CORE_TASKS=1 beside Tasks")
    if not MODE:
        return

    d.feature("modules", "module.personal-todos")
    state = {"items": _items()}
    d.on_reset(lambda: state.update(items=_items()))

    def find(item_id):
        return next((x for x in state["items"] if x["id"] == item_id), None)

    def listed(h, req):
        h.send_json({"items": [x for x in state["items"] if not x.get("schedule_only")]})

    def one(h, req):
        item = find(req.match["id"])
        if item is None:
            return h.send_json({"error": "personal to-do not found", "code": "not_found"}, 404)
        h.send_json({"item": item})

    def edit(h, req):
        item = find(req.match["id"])
        if item is None:
            return h.send_json({"error": "personal to-do not found", "code": "not_found"}, 404)
        body = req.json()
        for key in ("title", "notes", "priority", "section", "checklist", "due_at", "due_date", "remind_at"):
            if key in body:
                if body[key] is None:
                    item.pop(key, None)
                else:
                    item[key] = body[key]
        if "done" in body:
            if body["done"]:
                item["done_at"] = _stamp(datetime.now())
            else:
                item.pop("done_at", None)
        item["updated_at"] = _stamp(datetime.now())
        h.send_json({"item": item})

    def create(h, req):
        body = req.json()
        now = _stamp(datetime.now())
        item = {k: v for k, v in body.items() if v is not None}
        item.update(id="todo_pt_new_%d" % len(state["items"]), created_at=now, updated_at=now)
        state["items"].insert(0, item)
        h.send_json({"item": item}, 201)

    def calendar(h, req):
        start, end = (req.query.get("from") or [""])[0], (req.query.get("to") or [""])[0]
        show_done = (req.query.get("show_done") or ["false"])[0] == "true"
        entries = []
        for item in state["items"]:
            day = _calendar_day(item)
            done = bool(item.get("done_at"))
            if day is None or not start <= day < end or done and not show_done:
                continue
            entry = {"id": item["id"], "title": item["title"], "day": day, "all_day": not item.get("due_at"),
                     "done": done, "reminding": bool(item.get("remind_at")) and not done and not item.get("reminded_at")}
            if item.get("due_at"):
                entry["due_at"] = item["due_at"]
            if item.get("schedule_only"):
                entry["schedule_only"] = True
            entries.append(entry)
        entries.sort(key=lambda e: (e["day"], not e["all_day"], e.get("due_at", ""), e["id"]))
        zone = datetime.now().astimezone().tzname() or "UTC"
        h.send_json({"time_zone": zone, "entries": copy.deepcopy(entries)})

    d.route("GET", PREFIX + r"/items", listed)
    d.route("POST", PREFIX + r"/items", create)
    d.route("GET", PREFIX + r"/items/(?P<id>[^/?]+)", one)
    d.route("PATCH", PREFIX + r"/items/(?P<id>[^/?]+)", edit)
    d.route("GET", PREFIX + r"/calendar", calendar)
