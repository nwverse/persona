"""Exact, unambiguous person resolution for the people_lookup extension point."""
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait
import re
import threading
import time

POSITIVE_TTL = 300.0
NEGATIVE_TTL = 60.0
CACHE_MAX = 512
BATCH_MAX = 30
MAX_CONCURRENT = 4
BATCH_BUDGET_SECONDS = 2.4

_PREFIXES = frozenset(("lark", "feishu", "larkx"))
_SAFE_HANDLE_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._@-]{0,127}$")

# Localized labels for profile card fields and actions (en, zh-Hans, ja).
_LABELS = {
    "en": {
        "source": "Lark",
        "department": "Department",
        "email": "Email",
        "bio": "Bio",
        "en_name": "English name",
        "message": "Message",
        "copy_id": "Copy ID",
        "profile": "Profile",
    },
    "zh-Hans": {
        "source": "飞书",
        "department": "部门",
        "email": "邮箱",
        "bio": "简介",
        "en_name": "英文名",
        "message": "发消息",
        "copy_id": "复制 ID",
        "profile": "个人主页",
    },
    "ja": {
        "source": "Lark",
        "department": "部署",
        "email": "メール",
        "bio": "自己紹介",
        "en_name": "英語名",
        "message": "メッセージ",
        "copy_id": "ID をコピー",
        "profile": "プロフィール",
    },
}


def _normalize_ui_lang(raw):
    s = str(raw or "").strip().lower()
    if s.startswith("zh"):
        return "zh-Hans"
    if s.startswith("ja"):
        return "ja"
    return "en"


def _labels(ui_lang):
    return _LABELS[_normalize_ui_lang(ui_lang)]


def parse_lark_person_query(raw):
    """Extract a normalized query token if raw is eligible for larkx people lookup.

    Accepts plain handles/names/emails, @handle, lark:<id>/feishu:<id>/larkx:<id>,
    or persona://person/<prefix>/<id>. Rejects queries explicitly scoped to other
    providers (for example persona://person/github/... or github:...).
    """
    if not isinstance(raw, str):
        return ""
    s = raw.strip()
    if not s or len(s) > 128 or "\n" in s or "\r" in s:
        return ""
    low = s.lower()
    if low.startswith("persona://person/"):
        rest = s[len("persona://person/"):]
        if "/" in rest:
            prefix, ident = rest.split("/", 1)
            if prefix.lower() not in _PREFIXES:
                return ""
            s = ident.strip()
        else:
            s = rest.strip()
    elif ":" in s and not s.startswith("@"):
        prefix, ident = s.split(":", 1)
        if prefix.lower() not in _PREFIXES:
            return ""
        s = ident.strip()
    if s.startswith("@"):
        s = s[1:].strip()
    if not s or "/" in s or "\\" in s:
        return ""
    return s


def _normalize_candidate(item):
    """Normalize a backend search / contact record into a common dict, or None if not a human user."""
    if not isinstance(item, dict):
        return None
    kind = str(item.get("type") or item.get("kind") or "user").strip().lower()
    if kind not in ("user", "person", "member", ""):
        return None
    uid = str(item.get("id") or item.get("user_id") or "").strip()
    name = str(item.get("name") or item.get("title") or item.get("real_name") or "").strip()
    if not uid or not name:
        return None
    email = str(item.get("email") or item.get("enterprise_email") or "").strip()
    handle = str(item.get("handle") or item.get("username") or item.get("alias") or "").strip()
    if not handle and "@" in email:
        handle = email.split("@", 1)[0].strip()
    en_name = str(item.get("en_name") or item.get("enUsName") or "").strip()
    department = str(item.get("department") or item.get("dept") or item.get("subtitle") or "").strip()
    description = str(item.get("description") or item.get("signature") or item.get("bio") or "").strip()
    avatar = str(item.get("avatar_url") or item.get("avatar_ref") or item.get("avatar") or "").strip()
    if avatar and not avatar.startswith("https://") and not avatar.startswith("media/"):
        avatar = ""
    url = str(item.get("url") or "").strip()
    if url and not url.startswith("https://"):
        url = ""
    return {
        "id": uid,
        "name": name,
        "en_name": en_name,
        "handle": handle,
        "email": email,
        "department": department,
        "description": description,
        "avatar_ref": avatar,
        "url": url,
    }


def _candidate_keys(cand):
    """Exact match keys (case-insensitive) for a normalized user candidate."""
    keys = set()
    for val in (cand["id"], cand["name"], cand["en_name"], cand["handle"], cand["email"]):
        v = val.strip().lower()
        if v:
            keys.add(v)
    if "@" in cand["email"]:
        prefix = cand["email"].split("@", 1)[0].strip().lower()
        if prefix:
            keys.add(prefix)
    return keys


class PeopleLookup:
    """Bounded TTL cache and exact-unique person resolver backed by larkx's store and backend."""

    def __init__(self, connector, *, clock=time.monotonic, batch_budget=BATCH_BUDGET_SECONDS, max_workers=MAX_CONCURRENT):
        self._connector = connector
        self._clock = clock
        self._batch_budget = batch_budget
        self._max_workers = max(1, int(max_workers))
        self._lock = threading.Lock()
        self._cache = {}  # (account_gen, normalized_query_lower) -> (expires, candidate_or_None)
        self._by_id = {}  # (account_gen, user_id) -> (expires, candidate)

    def clear(self):
        with self._lock:
            self._cache.clear()
            self._by_id.clear()

    def resolve(self, params):
        raw_queries = params.get("queries") if isinstance(params, dict) else None
        if not isinstance(raw_queries, list) or not raw_queries:
            return {"matches": []}
        ui_lang = params.get("ui_lang") if isinstance(params, dict) else ""
        items = []
        seen = set()
        unique_tokens = {}  # lower(token) -> token
        for raw in raw_queries[:BATCH_MAX]:
            if not isinstance(raw, str) or raw in seen:
                continue
            seen.add(raw)
            token = parse_lark_person_query(raw)
            if not token:
                continue
            key = token.lower()
            items.append((raw, token, key))
            if key not in unique_tokens:
                unique_tokens[key] = token
        if not items:
            return {"matches": []}

        gen = self._account_gen()
        now = self._clock()
        resolved = {}
        uncached = []
        with self._lock:
            for key, token in unique_tokens.items():
                hit = self._cache.get((gen, key))
                if hit and hit[0] > now:
                    if hit[1] is not None:
                        resolved[key] = hit[1]
                else:
                    uncached.append((key, token))

        if len(uncached) == 1:
            key, token = uncached[0]
            cand = self._resolve_one(token)
            if cand is not None:
                resolved[key] = cand
        elif len(uncached) > 1:
            self._resolve_batch_parallel(uncached, resolved)

        matches = []
        for raw, _, key in items:
            cand = resolved.get(key)
            if cand is not None:
                matches.append(self._to_match(raw, cand, ui_lang))
        return {"matches": matches}

    def _resolve_batch_parallel(self, uncached, resolved):
        """Fetch uncached tokens concurrently with a soft wall-clock deadline so slow searches return partial results."""
        deadline = time.monotonic() + self._batch_budget
        workers = min(self._max_workers, len(uncached))
        pool = ThreadPoolExecutor(max_workers=workers, thread_name_prefix="larkx-people")
        try:
            future_to_key = {pool.submit(self._resolve_one, token): key for key, token in uncached}
            pending = set(future_to_key.keys())
            while pending:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    break
                done, pending = wait(pending, timeout=remaining, return_when=FIRST_COMPLETED)
                if not done:
                    break
                for fut in done:
                    key = future_to_key[fut]
                    try:
                        cand = fut.result()
                    except Exception:
                        cand = None
                    if cand is not None:
                        resolved[key] = cand
            for fut in pending:
                fut.cancel()
        finally:
            pool.shutdown(wait=False)

    def card(self, params):
        raw_id = params.get("id") if isinstance(params, dict) else ""
        ui_lang = params.get("ui_lang") if isinstance(params, dict) else ""
        uid = parse_lark_person_query(str(raw_id or ""))
        if not uid:
            return {"found": False}
        gen = self._account_gen()
        now = self._clock()
        with self._lock:
            hit = self._by_id.get((gen, uid))
            if hit and hit[0] > now and hit[1] is not None:
                return self._to_card(hit[1], ui_lang)
        cand = self._resolve_one(uid)
        if cand is None:
            return {"found": False}
        return self._to_card(cand, ui_lang)

    def _account_gen(self):
        return getattr(self._connector, "_account_gen", 0)

    def _resolve_one(self, token):
        gen = self._account_gen()
        key = token.lower()
        now = self._clock()
        with self._lock:
            hit = self._cache.get((gen, key))
            if hit and hit[0] > now:
                return hit[1]

        cand, cacheable = self._lookup_exact_unique(token)
        if not cacheable:
            return cand
        ttl = POSITIVE_TTL if cand is not None else NEGATIVE_TTL
        expires = self._clock() + ttl
        with self._lock:
            if len(self._cache) >= CACHE_MAX:
                self._cache.clear()
            self._cache[(gen, key)] = (expires, cand)
            if cand is not None:
                if len(self._by_id) >= CACHE_MAX:
                    self._by_id.clear()
                self._by_id[(gen, cand["id"])] = (expires, cand)
        return cand

    def _lookup_exact_unique(self, token):
        key = token.lower()
        candidates = {}

        def add_candidate(raw_item):
            c = _normalize_candidate(raw_item)
            if c is None:
                return
            if key in _candidate_keys(c):
                prev = candidates.get(c["id"])
                if prev is None:
                    candidates[c["id"]] = c
                else:
                    # Merge richer metadata when both local store and backend return the same user.
                    merged = dict(prev)
                    for field, val in c.items():
                        if val and not merged.get(field):
                            merged[field] = val
                    candidates[c["id"]] = merged

        # 1. Local SQLite store: names table (exact id or exact name).
        store = getattr(self._connector, "store", None)
        if store is not None and hasattr(store, "find_names"):
            for uid, name in store.find_names(token):
                add_candidate({"type": "user", "id": uid, "name": name})

        # 2. Backend live search when signed in (only if local store didn't already yield a rich match,
        # or to enrich handle/email/department/avatar).
        backend_failed = False
        signed_in = bool(getattr(self._connector, "_signed_in", False))
        backend = getattr(self._connector, "backend", None)
        if signed_in and backend is not None and hasattr(backend, "search"):
            try:
                found = backend.search(token) or []
            except Exception:
                backend_failed = True
                found = []
            for item in found:
                add_candidate(item)

        if len(candidates) != 1:
            return None, not backend_failed
        return next(iter(candidates.values())), True

    @staticmethod
    def _to_match(query, cand, ui_lang=""):
        labels = _labels(ui_lang)
        match = {
            "query": query,
            "id": cand["id"],
            "name": cand["name"],
            "source_label": labels["source"],
            "has_card": True,
        }
        if cand["handle"]:
            match["handle"] = cand["handle"]
        elif cand["email"]:
            match["handle"] = cand["email"]
        subtitle = cand["department"] or cand["description"]
        if subtitle:
            match["subtitle"] = subtitle
        if cand["avatar_ref"]:
            match["avatar_ref"] = cand["avatar_ref"]
        if cand["url"]:
            match["url"] = cand["url"]
        fields = _build_fields(cand, 4, labels)
        if fields:
            match["card_fields"] = fields
        actions = _build_actions(cand, labels)
        if actions:
            match["actions"] = actions
        return match

    @staticmethod
    def _to_card(cand, ui_lang=""):
        labels = _labels(ui_lang)
        card = {
            "found": True,
            "id": cand["id"],
            "name": cand["name"],
            "source_label": labels["source"],
        }
        if cand["handle"]:
            card["handle"] = cand["handle"]
        elif cand["email"]:
            card["handle"] = cand["email"]
        subtitle = cand["department"] or cand["description"]
        if subtitle:
            card["subtitle"] = subtitle
        if cand["avatar_ref"]:
            card["avatar_ref"] = cand["avatar_ref"]
        if cand["url"]:
            card["url"] = cand["url"]
        fields = _build_fields(cand, 8, labels)
        if fields:
            card["card_fields"] = fields
        actions = _build_actions(cand, labels)
        if actions:
            card["actions"] = actions
        return card


def _build_fields(cand, limit, labels):
    fields = []
    for label, value in (
        (labels["department"], cand["department"]),
        (labels["email"], cand["email"]),
        (labels["bio"], cand["description"]),
        (labels["en_name"], cand["en_name"] if cand["en_name"] != cand["name"] else ""),
    ):
        if value and len(fields) < limit:
            fields.append({"label": label, "value": value})
    return fields


def _build_actions(cand, labels):
    actions = [
        {
            "kind": "open_chat",
            "label": labels["message"],
            "messaging_source": "larkx",
            "user_id": cand["id"],
        },
        {
            "kind": "copy_id",
            "label": labels["copy_id"],
            "value": cand["handle"] or cand["id"],
        },
    ]
    if cand["url"]:
        actions.insert(0, {"kind": "open_url", "label": labels["profile"], "url": cand["url"]})
    return actions
