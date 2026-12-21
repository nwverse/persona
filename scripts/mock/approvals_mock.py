"""Opt-in card submission probe and a blocked decision in the main task tray."""

import os
from urllib.parse import unquote


def register(d):
    d.help("MOCK_APPROVALS=1  Count card submissions and block the MOCK_TASKS=1 MOCK_TASK_DECISION=1 MOCK_DECISIONS=1 round.")
    if os.environ.get("MOCK_APPROVALS") != "1":
        return
    hub = d.hub
    task = "todo_task_tests"
    ask = hub.TODO_ASKS.get(task)
    if ask and hub.MOCK_DECISIONS:
        ask.update(delivery="blocked", chosen=hub.DECISION_FIELDS[task]["options"][0]["label"])
    attempts = {}
    declines = []

    def reset():
        with hub.REQUEST_LOCK:
            attempts.clear()
            declines.clear()
            hub.BRIEF_ACCEPTED.discard(task)
            # Leave the consumed one-shot handoff closed; the next phase injects fresh ask_user turns.
            for rows in (hub.INTERACTIONS, hub.RESOLVED, hub.INTERACTION_HISTORY):
                rows[:] = [row for row in rows if not row["id"].startswith("ix_assistant_ask_")]

    def observe(h, req):
        # Count arrivals before the stock slow handler sleeps. /mock/resolved still owns completed bodies.
        key = req.match["id"]
        with hub.REQUEST_LOCK:
            attempts[key] = attempts.get(key, 0) + 1
        if key == "ix_secret_handoff":
            try:
                body = req.json()
            except ValueError:
                return h.send_json({"error": "invalid JSON"}, 400)
            if not isinstance(body, dict):
                return h.send_json({"error": "expected a resolution"}, 400)
            features = [f.strip() for f in h.headers.get("X-Persona-Features", "").split(",")]
            if body.get("allow") is True and "secret_handoff" not in features:
                return h.send_json({"error": "card feature required"}, 403)
        return False

    def decline(h, req):
        if not ask or ask.get("delivery") != "blocked":
            return False
        current = "todo:decision@" + hub.TODO_ASKED_AT
        with hub.REQUEST_LOCK:
            # Count stale and malformed attempts too, but never echo arbitrary bodies or header values.
            entry = {}
            declines.append(entry)
            if task in hub.BRIEF_ACCEPTED or unquote(req.match["ask"]) != current:
                return h.send_json({"error": "round changed"}, 409)
            try:
                body = req.json()
            except ValueError:
                return h.send_json({"error": "invalid JSON"}, 400)
            if not h.headers.get("X-Persona-Op-Id") or body != {"outcome": "decline"}:
                return h.send_json({"error": "expected a decline and operation id"}, 400)
            entry.update(ask=current, body=body)
            hub.BRIEF_ACCEPTED.add(task)
            todo = next(t for t in hub.TODOS if t["id"] == task)
            todo["supervision"]["state"] = ""
        h.send_json({"ok": True})
        hub.push_todos()

    def inspect(h, req):
        with hub.REQUEST_LOCK:
            snapshot = {"attempts": dict(attempts), "declines": list(declines)}
        h.send_json(snapshot)

    d.on_reset(reset)
    d.route("GET", r"/mock/approvals-log", inspect)
    d.route("POST", r"/api/v1/interactions/(?P<id>ix_secret_handoff|ix_assistant_ask_\d+_[0-9a-f]{6})/resolve", observe)
    d.route("POST", r"/api/v1/tasks/todo_task_tests/asks/(?P<ask>[^/]+)/answer", decline)
