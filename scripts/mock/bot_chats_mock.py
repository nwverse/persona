"""The chats of an Orca bot (#50237, the server's side #50238): on top of orca_bots_mock's bots.

MOCK_BOT_CHATS=1 (with MOCK_ORCA_BOTS=1) gives every bot its id and a list of chats. "Release bot" also has a branch chat,
"Launch week plan", with a question of its own, so two questions wait in two chats; an automatic run, a closed chat the hub
opens, one it cannot, and an open one Persona has not listed. POST …/chats starts a chat once per clientId.

GET /mock/bot-chats answers what was asked: every start's clientId and the chats there are. ?lose=1 does the next start and
drops its answer (502); ?unresolved=1 answers the next one bot_chat_unresolved; ?readonly=1 allows no new chat;
?move_home=1 gives Release bot a new Home Chat; ?reset=1 (as /mock/reset) puts it all back.
Checked by scripts/mock/test_bot_chats_mock.py; apple/PersonaUITests/BotChatsUITests.swift runs against it.
"""
import os
import time

import orca_bots_mock as bots

HELP = "MOCK_BOT_CHATS=1  with MOCK_ORCA_BOTS=1, the bots' chats: a question in a branch chat, the list, one new chat per clientId (#50237)"
KEY = "release"
BRANCH, RUN, CLOSED = ("b0755000-0000-4000-9000-%012x" % n for n in (1, 2, 3))
ASK = "Launch on Tuesday or Thursday?"
HUB = None
STATE = {}


def fresh():
    return {"starts": [], "receipts": {}, "made": {}, "home": None, "opened": False, "lose": False, "unresolved": False, "readonly": False}


def now():
    return int(time.time() * 1000)


def home_of(key):
    return STATE["home"] if key == KEY and STATE["home"] else bots.chat_of(key)


def session(entry, sid, title, home=False, words="", state=("idle", "idle"), pending=0):
    """A chat of `entry`'s as an ordinary session of its computer, beside the bot's Home Chat."""
    key, name, mid = entry[0], entry[1], entry[2]
    like = next(s for s in HUB.SESSIONS if s["session_id"] == bots.chat_of(key))
    made = HUB.sess(mid, sid, title, like["cwd"], state[0], state[1], name, like["space_index"], title, 2, 1, words, agent=like["agent"], pending=pending,
                    space_kind="orca", space_id=like["space_id"], workspace_id=like["workspace_id"], slot_id="tab-" + sid, tab_id="tab-" + sid,
                    pane_id="orca:tab-%s:leaf1" % sid, bot={"id": bots.source_of(key), "name": name, "home": home})
    HUB.SESSIONS.append(made)
    HUB.ITEMS[sid] = [HUB.it("user", "text", 3, text=title), HUB.it("assistant", "text", 2, text=words)] if words else []
    return made


def row(entry, plain=bots.row):
    out = plain(entry)
    bot = out.get("bot")
    if not bot or "sessionId" not in bot:
        return out
    key = entry[0]
    bot.update(botId=bots.source_of(key), sessionId=home_of(key), chatsAvailable=bot["status"] != "unavailable")
    if key == KEY and bot["status"] == "needs_you":
        waiting = [{"id": "orcaitem_branch", "sessionId": BRANCH, "chatTitle": "Launch week plan", "ask": ASK}]
        if bot.get("ask"):
            waiting.append({"id": "orcaitem_" + key, "sessionId": bots.chat_of(key), "chatTitle": "Home", "ask": bot["ask"]})
        bot.update(waiting=waiting, needsYou=len(waiting), ask=ASK)
    return out


def chats(entry):
    key, title = entry[0], entry[1]
    out = [{"chatId": "home", "sessionId": home_of(key), "title": title, "home": True, "lastActiveMs": now()}]
    if key != KEY:
        return out
    if STATE["home"]:
        out.append({"chatId": "home-before", "sessionId": bots.chat_of(key), "lastActiveMs": now() - 60_000})
    out += [{"chatId": sid, "sessionId": sid, "lastActiveMs": at} for sid, at in STATE["made"].items()]
    return out + [
        {"chatId": "branch", "sessionId": BRANCH, "title": "Launch week plan", "lastActiveMs": now() - 120_000},
        {"chatId": "unlisted", "title": "Just opened on the computer", "lastActiveMs": now() - 180_000},
        {"chatId": "run", "sessionId": RUN, "title": "Nightly notes", "automatic": True, "lastActiveMs": now() - 3_600_000},
        {"chatId": "closed", "title": "Beta feedback", "closed": True, "canOpen": True, "lastActiveMs": now() - 86_400_000,
         **({"sessionId": CLOSED} if STATE["opened"] else {})},
        {"chatId": "gone", "title": "First draft", "closed": True},
    ]


def about(entry, **more):
    return {"machineId": entry[2], "botId": bots.source_of(entry[0]), **more}


def listed(h, req):
    entry = bots.of(req)
    if not entry:
        return False
    return h.send_json(about(entry, canCreate=not STATE["readonly"], chats=chats(entry)))


def wrong(entry, body):
    return body.get("machineId") != entry[2] or body.get("botId") != bots.source_of(entry[0])


def start(h, req):
    entry = bots.of(req)
    if not entry:
        return False
    body = req.json()
    client = body.get("clientId")
    if wrong(entry, body) or not client:
        return h.send_json({"error": "The request names another bot.", "code": "bad_request"}, 400)
    if STATE["readonly"]:
        return h.send_json({"error": "This device can't start chats.", "code": "forbidden"}, 403)
    STATE["starts"].append(client)
    if STATE["unresolved"]:
        STATE["unresolved"] = False
        return h.send_json({"error": "The chat may already be there.", "code": "bot_chat_unresolved"}, 409)
    sid = STATE["receipts"].get(client)
    if sid is None:
        sid = STATE["receipts"][client] = "b0755000-0000-4000-a000-%012x" % (len(STATE["receipts"]) + 1)
        STATE["made"][sid] = now()
        session(entry, sid, "")
    bots.changed(entry[0])
    if STATE["lose"]:
        STATE["lose"] = False
        return h.send_json({"error": "The computer didn't answer in time.", "code": "bot_chat_unavailable"}, 502)
    return h.send_json(about(entry, chatId=sid, sessionId=sid))


def reopen(h, req):
    entry = bots.of(req)
    if not entry:
        return False
    body = req.json()
    if wrong(entry, body) or body.get("chatId") != "closed":
        return h.send_json({"error": "No such chat.", "code": "bot_chat_unsupported"}, 404)
    if not STATE["opened"]:
        STATE["opened"] = True
        session(entry, CLOSED, "Beta feedback", words="Eleven of the fourteen testers want the export.")
    return h.send_json(about(entry, chatId="closed", sessionId=CLOSED))


def move_home():
    """Release bot gets a new Home Chat, as the computer's New Home does; the old one is titled "Home" from then on, Orca's word and no name."""
    entry = next(b for b in bots.BOTS if b[0] == KEY)
    STATE["home"] = "b0755000-0000-4000-b000-000000000001"
    for s in HUB.SESSIONS:
        if s["session_id"] == bots.chat_of(KEY):
            s.update(title="Home", bot={**s["bot"], "home": False, "untitled": True}, rev=s.get("rev", 0) + 1)
    session(entry, STATE["home"], entry[1], home=True)
    HUB.broadcast({"type": "sessions", "machine_id": entry[2], "sessions": [s for s in HUB.SESSIONS if s["machine_id"] == entry[2]]})
    bots.changed(KEY)


def control(h, req):
    query = {k: v[0] for k, v in req.query.items()}
    if "reset" in query:
        reset()
    for name in ("lose", "unresolved", "readonly"):
        if name in query:
            STATE[name] = query[name] != "0"
    if query.get("move_home") == "1" and not STATE["home"]:
        move_home()
    return h.send_json({"starts": STATE["starts"], "made": list(STATE["made"]), "home": home_of(KEY)})


def reset():
    STATE.clear()
    STATE.update(fresh())
    HUB.SESSIONS[:] = [s for s in HUB.SESSIONS if not s["session_id"].startswith(("b0755000-0000-4000-9", "b0755000-0000-4000-a", "b0755000-0000-4000-b"))]
    HUB.INTERACTIONS[:] = [i for i in HUB.INTERACTIONS if i["id"] != "orcaitem_branch"]
    install()


def install():
    entry = next(b for b in bots.BOTS if b[0] == KEY)
    home = next(s for s in HUB.SESSIONS if s["session_id"] == bots.chat_of(KEY))
    home.update(title=entry[1], bot={"id": bots.source_of(KEY), "name": entry[1], "home": True})
    branch = session(entry, BRANCH, "Launch week plan", words="Both days are free. Tuesday gives us the longer window.", state=("blocked", "needs_you"), pending=1)
    session(entry, RUN, "Nightly notes", words="Nothing new to add to the notes.")
    for i in HUB.INTERACTIONS:
        if i["id"] == "orcaitem_" + KEY:
            i["bot"] = dict(home["bot"])
    HUB.INTERACTIONS.append({
        "id": "orcaitem_branch", "machine_id": entry[2], "session_id": BRANCH, "session_title": "Launch week plan", "cwd": branch["cwd"], "kind": "question",
        "created_at": HUB.ago(minutes=1), "expires_at": HUB.later(hours=24), "tool_name": "AskUserQuestion", "tool_use_id": "orcaitem_branch", "bot": dict(branch["bot"]),
        "questions": [{"question": ASK, "header": "Launch", "multi_select": False, "options": [
            {"label": "Tuesday", "description": "The longer window"}, {"label": "Thursday", "description": "Two more days to test"}]}]})


def register(d):
    global HUB
    d.help(HELP)
    if os.environ.get("MOCK_BOT_CHATS") != "1" or os.environ.get("MOCK_ORCA_BOTS") != "1":
        return
    HUB = d.hub
    bots.row = row
    STATE.update(fresh())
    install()
    d.route("GET", r"/api/v1/agents/sessions/(?P<id>[^/]+)/chats", listed)
    d.route("POST", r"/api/v1/agents/sessions/(?P<id>[^/]+)/chats", start)
    d.route("POST", r"/api/v1/agents/sessions/(?P<id>[^/]+)/chats/open", reopen)
    d.route("GET", "/mock/bot-chats", control)
    d.on_reset(reset)
