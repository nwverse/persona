"""An Agent started on a model of its own, before its first reply (#27911), for the apps' before / after screenshots.

MOCK_REQUESTED_MODEL=1: MacBook's weather space gets one more tab, an Agent Persona started with claude-fable-5-2 a
minute ago that has not answered yet. The node already reports `requested_model` for it; its `model` (what the replies
name) is still empty. The rows, the space's tab list and the avatar name the requested model as the web's
sessionDisplayModel does. `-openSession macbook/c7d1e2f3-0000-4000-8000-00000002791a -showSpaceTabs YES` opens the
space's tab list over its chat. Synthetic names only.
"""
import os

MODE = os.environ.get("MOCK_REQUESTED_MODEL", "")
AGENT = "c7d1e2f3-0000-4000-8000-00000002791a"
REQUESTED = "claude-fable-5-2"


def add(hub):
    """The Agent, once: a reset that rebuilt the sessions gets it back."""
    if any(x["session_id"] == AGENT for x in hub.SESSIONS):
        return
    s = hub.sess("macbook", AGENT, "Draft the store listing", "/Users/me/code/weather", "working", "working", "weather",
                 1, "listing", 5, 1, "", requested_model=REQUESTED)
    s.pop("model", None)  # no reply has named a model yet
    s.pop("last_text", None)
    hub.SESSIONS.append(s)
    hub.ITEMS[AGENT] = [hub.it("user", "text", 1, text="Draft the App Store listing for the weather app.")]


def register(d):
    d.help("MOCK_REQUESTED_MODEL=1  MacBook's weather space gets an Agent started on claude-fable-5-2 that has not "
           "answered yet: requested_model set, model empty (#27911)")
    if not MODE:
        return
    add(d.hub)
    d.on_reset(lambda: add(d.hub))
