"""A rented computer that went offline, for the fake hub (docs/design/machine-cloud-ops.md "Start and reconnect").

MOCK_MACHINE_CLOUD=1 with MOCK_MACHINE_ALERTS=1 links the fleet's offline computer (`nas`, here "Cloud Studio") to an
instance of a made-up cloud provider and answers the cloud routes. No provider is ever asked. GET /mock/machine_cloud
takes `scenario` (which also starts over) and `speed` (seconds each phase lasts), and answers the requests received:

  ok              start, running, online (the default)
  no_capacity     the first start is refused with 503 capacity, the next one works
  never_connects  the instance runs but the computer stays offline; its next Reconnect brings it online
  unknown         the provider cannot tell the instance's state
  provider_off    the extension is switched off
"""
import json
import os
import threading
import time
from datetime import datetime, timezone
from urllib.parse import parse_qs, urlparse

ON = os.environ.get("MOCK_MACHINE_CLOUD") == "1"
MID = "nas"
SCENARIOS = ("ok", "no_capacity", "never_connects", "unknown", "provider_off")
PROVIDER = {"extension": "cloud-hosts", "id": "lightning", "name": "Lightning AI", "vendor": "lightning"}
BINDING = {"machine_id": MID, "extension": "cloud-hosts", "provider": "lightning", "account": "default",
           "instance": "example-teamspace/example-studio", "bound_at": "2026-12-01T00:00:00Z",
           "provider_name": "Lightning AI", "vendor": "lightning", "display_name": "example-studio"}
CREDITS = "Credits left: 11.5 · next free credits Jan 1 · storage 6.2 of 10 GB free"

_lock = threading.Lock()
_state = {}


def _now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _reset(scenario="ok", speed=2.0):
    _state.update(scenario=scenario, speed=speed, started=None, starts=0, reconnects=0, ended=None, requests=[])


_reset()


def install(machines):
    m = next(m for m in machines if m["id"] == MID)
    m.update(name="Cloud Studio", kind="link", online=False, error_code="link_offline",
             error="waiting for this computer's Persona Link to connect")
    m.pop("ssh_host", None)


def _phase():
    """(instance state, recovery) now, from the time since the start."""
    s = _state
    if s["scenario"] == "unknown":
        return "unknown", None
    if s["started"] is None:
        return "stopped", None
    gone = time.time() - s["started"]
    rec = {"phase": "starting", "started_at": s["started_at"]}
    if gone < s["speed"]:
        return "starting", rec
    if gone < 2 * s["speed"]:
        return "running", dict(rec, phase="reconnecting")
    if s["scenario"] == "never_connects":
        return "running", dict(rec, phase="failed", error="Cloud Studio did not come back online in time.")
    return "running", dict(rec, phase="done")


def _machine():
    state, recovery = _phase()
    binding = dict(BINDING, state=state)
    if _state["scenario"] == "provider_off":
        return {"bound": True, "binding": dict(BINDING), "problem": {
            "extension": "cloud-hosts", "provider": "lightning", "provider_name": "Lightning AI", "code": "provider_off",
            "error": "The extension for this cloud server is off."}}
    detail = {"stopped": "Went to sleep after being idle · " + CREDITS,
              "running": "Persona Link must start from ~/.lightning_studio/on_start.sh · " + CREDITS}.get(state, CREDITS)
    actions = {"stopped": ["start"], "running": ["stop"]}.get(state, [])
    out = {"bound": True, "binding": binding, "host": {
        **{k: BINDING[k] for k in ("extension", "provider", "provider_name", "vendor", "machine_id")},
        "instance": {"account": BINDING["account"], "id": BINDING["instance"], "display_name": BINDING["display_name"],
                     "state": state, "state_detail": detail, "spec": {"size": "cpu-4", "cpu": 4},
                     "console_url": "https://lightning.ai/", "observed_at": _now()},
        "actions": [{"action": a, "safety": "confirm"} for a in actions]
        + [{"action": "sync_ip", "safety": "read"}, {"action": "console", "safety": "read"}]}}
    if recovery:
        out["recovery"] = recovery
    return out


def _set_online(machines, push, online):
    m = next(m for m in machines if m["id"] == MID)
    if m["online"] == online:
        return
    m["online"] = online
    if online:
        m.pop("error", None)
        m.pop("error_code", None)
    else:
        m.update(error_code="link_offline", error="waiting for this computer's Persona Link to connect")
    push()


def route(h, method, machines, push):
    """Answers the cloud routes and this mock's own; True when it did."""
    if not ON:
        return False
    url = urlparse(h.path)
    p = url.path
    with _lock:
        if p == "/mock/machine_cloud":
            q = parse_qs(url.query)
            if "scenario" in q:
                if q["scenario"][0] not in SCENARIOS:
                    h.send_json({"error": "unknown scenario"}, 400)
                    return True
                _reset(q["scenario"][0], float(q.get("speed", ["2"])[0]))
                _set_online(machines, push, False)
            h.send_json({"scenario": _state["scenario"], "requests": _state["requests"], "reconnects": _state["reconnects"]})
            return True
        if p == "/api/v1/extensions/-/cloud" and method == "GET":
            h.send_json({"providers": [PROVIDER]})
            return True
        if p == "/api/v1/extensions/-/cloud/bindings" and method == "GET":
            h.send_json({"bindings": [_machine()["binding"]]})
            return True
        if p == "/api/v1/extensions/-/cloud/instances" and method == "GET":
            h.send_json({"hosts": [], "problems": []})
            return True
        if p == "/api/v1/machines/%s/reconnect" % MID and method == "POST":
            _state["reconnects"] += 1
            if _phase()[0] == "running" and _state["reconnects"] >= 1:
                threading.Timer(1.5, lambda: _set_online(machines, push, True)).start()
            h.send_json({"ok": True})
            return True
        if p == "/api/v1/machines/%s/cloud" % MID and method == "GET":
            out = _machine()
            if out.get("recovery", {}).get("phase") == "done":
                _set_online(machines, push, True)
            h.send_json(out)
            return True
        if p == "/api/v1/machines/%s/cloud/actions" % MID and method == "POST":
            req = json.loads(h.last_body or b"{}")
            _state["requests"].append(req)
            if req.get("action") != "start" or not req.get("confirm"):
                h.send_json({"error": "This server doesn't offer that now.", "code": "unsupported"}, 422)
                return True
            _state["starts"] += 1
            if _state["scenario"] == "no_capacity" and _state["starts"] == 1:
                h.send_json({"error": "The provider has no capacity for it right now.", "code": "capacity",
                             "detail": "Lightning AI: no machines of this type are free"}, 503)
                return True
            _state.update(started=time.time(), started_at=_now())
            out = _machine()
            h.send_json({"status": "accepted", "host": out["host"], "recovery": out["recovery"]}, 202)
            return True
    return False
