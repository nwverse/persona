"""Show badge in navigation: whether an extension's badges count in the apps' navigation (docs/extensions/extensions.md
"Badges", #53043).

MOCK_NAV_BADGE=1, with MOCK_EXTENSIONS=1: example-gateway has the switch. Its page "usage" has a badge; turning the switch
off marks that page's place and tells every app, as the hub does. GET /mock/nav_badge?text=12 has the extension say another
badge (none without text). MOCK_NAV_BADGE=fail refuses each change. Without the switch this is a hub from before it.
"""
import os

MODE = os.environ.get("MOCK_NAV_BADGE", "")
EXT = "example-gateway"
HELP = ("MOCK_NAV_BADGE=1  With MOCK_EXTENSIONS=1: example-gateway's Show badge in navigation; fail: each change is refused; "
        "GET /mock/nav_badge?text=12 changes its badge (#53043)")


def register(d):
    d.help(HELP)
    hub = d.hub
    if not MODE or EXT not in hub.PLUGINS:
        return
    hub._PLUGIN_VIEW.append("nav_badge")
    page = next(u for u in hub.PLUGINS[EXT]["ui"] if u["placement"] == "nav_page")
    first = page.get("badge")

    def become(on, badge):
        hub.PLUGINS[EXT]["nav_badge"] = on
        page.update(badge=badge, badge_off=not on)
        for key in ("badge", "badge_off"):
            if not page[key]:
                del page[key]
        event = {"id": page["id"], "badge": badge, "badge_off": not on}
        hub.broadcast({"type": "plugin_ui", "plugin": EXT, **event})
        hub.broadcast({"type": "extension_ui", "extension": EXT, **event})

    def choose(h, req):
        if MODE == "fail":
            h.send_json({"error": "The change could not be saved", "code": "internal"}, 500)
            return
        become((req.json() or {}).get("enabled") is True, page.get("badge"))
        h.send_json({k: v for k, v in hub._plugin_needs(hub.PLUGINS[EXT]).items() if v is not None})

    def say(h, req):
        text = (req.query.get("text") or [""])[0]
        become(hub.PLUGINS[EXT]["nav_badge"], {"text": text} if text else None)
        h.send_json({"ok": True})

    become(True, first)
    d.route("PUT", r"/api/v1/(?:extensions|plugins)/%s/-/nav-badge" % EXT, choose)
    d.route("GET", "/mock/nav_badge", say)
    d.on_reset(lambda: become(True, first))
