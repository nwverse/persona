"""First-use sharing fixture. Conversation creation and protocol-2 calls stay with the real mock handlers."""
import os
from datetime import datetime, timezone


HUB = "https://hub.example.test"
SITES = {
    "default": dict(ready=True, origin=HUB, default_origin=HUB, source="default", can_edit=True),
    "same": dict(ready=True, origin=HUB, default_origin=HUB, source="settings", can_edit=True),
    "public": dict(ready=True, origin="https://share.example.test", default_origin=HUB, source="settings", can_edit=True),
    "private": dict(ready=False, origin="", private_network=True, reason="private_network", can_edit=False),
}
LINKS = "/api/v1/assistant-shares"
REVIEWS = "/api/v1/review-shares"
SITE = "/api/v1/sharing/site"


def register(d):
    if os.environ.get("MOCK_SHARING") != "1":
        return
    d.help("MOCK_SHARING=1  Share the main chat or a document; POST /mock/sharing {site: default|same|public|private}")
    reads, writes, shares, reviews = [], [], [], []
    site = SITES["default"]

    def reset():
        nonlocal site
        site = SITES["default"]
        for rows in (reads, writes, shares, reviews):
            rows.clear()

    def control(h, req):
        nonlocal site
        if req.method == "POST":
            mode = req.json().get("site")
            if mode not in SITES:
                return h.send_json({"error": "Unknown site"}, 400)
            site = SITES[mode]
        return h.send_json({"reads": reads, "writes": writes, "site": site})

    def read(h, req):
        reads.append(h.path)
        if req.path == SITE:
            return h.send_json(site)
        if req.path == LINKS:
            return h.send_json({"shares": shares})
        if req.path == REVIEWS:
            return h.send_json({"reviews": reviews})
        return h.send_json({"can_share": True, "snapshot_id": "snapshot-1", "snapshot_version": "v1",
                            "complete": True, "expires_at": "2099-01-01T00:00:00Z", "total_messages": 1,
                            "messages": [{"message_id": "m1", "role": "user", "text": "Plan a trip"}]})

    def write(h, req):
        body = req.json()
        writes.append({"method": req.method, "path": h.path, "body": body})
        if req.path == "/api/v1/assistant/conversations":
            return False  # Observe the request before MOCK_ASSISTANT_START_SECONDS, never synthesize its receipt.
        now = datetime.now(timezone.utc).isoformat()
        if req.method == "POST" and not site["ready"]:
            return h.send_json({"code": "public_origin_unavailable"}, 409)
        if req.path == LINKS:
            url = site["origin"] + "/share/" + "s" * 64
            share = dict(share_id="link-1", status="active", revision=3, content_version=1, public_url=url,
                         selection={"mode": "all", "count": 1}, created_at=now, expires_at="2099-01-01T00:00:00Z")
            shares.append(share)
            return h.send_json({"share": share, "public_url": url})
        if req.path == LINKS + "/link-1":
            if not shares or body != {"expected_revision": shares[0]["revision"]}:
                return h.send_json({"code": "revision_conflict"}, 409)
            shares[0].update(status="revoked", revision=4, public_url="")
            return h.send_json(shares[0])
        if req.path == REVIEWS:
            review = dict(id="review-1", title=body["title"], status="active", created_at=now,
                          source_machine=body.get("source_machine"), source_session=body.get("source_session"))
            reviews.append(review)
            return h.send_json({"review": review, "public_url": "/r/mock-review"})
        if not reviews:
            return h.send_json({"error": "Missing review"}, 404)
        reviews[0].update(status="revoked", revoked_at=now)
        return h.send_json({"review": reviews[0]})

    d.on_reset(reset)
    d.route(["GET", "POST"], "/mock/sharing", control)
    d.route("GET", LINKS + r"/conversations/[^/]+/[^/]+/share-catalog", read)
    for path in (SITE, LINKS, REVIEWS):
        d.route("GET", path, read)
    for path in (LINKS, REVIEWS, "/api/v1/assistant/conversations"):
        d.route("POST", path, write)
    d.route("DELETE", LINKS + "/link-1", write)
    d.route("DELETE", REVIEWS + "/review-1", write)
