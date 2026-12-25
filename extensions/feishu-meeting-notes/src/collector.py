"""Read existing Feishu artifacts on one selected computer."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import subprocess
import uuid
from contextlib import closing
from datetime import datetime, timedelta


class ReadError(Exception):
    pass


READS = {
    "self": ("contact", "+get-user"),
    "search": ("vc", "+search"),
    "detail": ("vc", "+detail"),
    "note": ("note", "+detail"),
    "document": ("docs", "+fetch"),
}


class Lark:
    def __init__(self, profile):
        self.profile = profile.strip()
        self.env = os.environ.copy()
        # A service may lack the interactive shell's Node version manager PATH.
        if not shutil.which("lark-cli"):
            for folder in sorted(Path.home().glob(".nvm/versions/node/*/bin"), reverse=True):
                if (folder / "lark-cli").is_file():
                    self.env["PATH"] = str(folder) + os.pathsep + os.defpath
                    break

    def __call__(self, op, **values):
        argv = ["lark-cli", *READS[op], "--as", "user"]
        if self.profile:
            argv.append("--profile=" + self.profile)
        argv.extend("--" + k.replace("_", "-") + "=" + v for k, v in values.items())
        try:
            result = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True,
                                    env=self.env, timeout=30, check=False)
            response = json.loads(result.stdout)
            if result.returncode or response.get("ok") is not True:
                raise ReadError(op)
            return response["data"]
        except (OSError, subprocess.TimeoutExpired, ValueError, KeyError, AttributeError):
            raise ReadError(op) from None


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def selected(title, config):
    def matches(key):
        return [word.strip().casefold() in title.casefold()
                for word in config.get(key, []) if word.strip()]
    include = matches("include")
    return (not include or any(include)) and not any(matches("exclude"))


def summary(markdown):
    """Export only recognized summary and task sections, never the source document."""
    accepted = {"总结", "摘要", "待办", "待办事项", "summary", "action items", "todos", "要約", "タスク"}
    lines = []
    keep = False
    for line in markdown.splitlines():
        heading = re.match(r"^#{1,6}\s+(.+)", line.strip())
        if heading:
            keep = heading[1].strip(" *:：").casefold() in accepted
        if keep:
            lines.append(line)
    return re.sub(r"\[([^\]]*)\]\([^)]+\)|<[^>]*>", r"\1", "\n".join(lines)).strip()


def timestamp(value):
    return datetime.fromisoformat(value).astimezone().isoformat()


class Collector:
    def __init__(self, folder, config, put):
        folder.mkdir(mode=0o700, parents=True, exist_ok=True)
        folder.chmod(0o700)
        self.path = folder / "notes.db"
        self.path.touch(mode=0o600, exist_ok=True)
        self.path.chmod(0o600)
        self.cfg, self.put = config, put
        self.read = Lark(config.get("profile", ""))
        self.queue_key = digest(self.read.profile)
        with closing(self.connect()) as db:
            db.executescript("""
                CREATE TABLE IF NOT EXISTS meetings(
                    id TEXT, owner TEXT, title TEXT, started TEXT, ended TEXT,
                    status TEXT, notes TEXT, transcript TEXT, published TEXT DEFAULT '', PRIMARY KEY(owner,id));
                CREATE TABLE IF NOT EXISTS manual_scans(
                    profile TEXT PRIMARY KEY, ticket TEXT NOT NULL);
                CREATE TABLE IF NOT EXISTS scans(
                    scope TEXT PRIMARY KEY, completed INTEGER, report TEXT);
                -- Repair partial states saved by builds that judged only the latest fetch.
                UPDATE meetings SET status='ready'
                    WHERE status NOT IN ('ready','expired') AND notes!='' AND transcript!='';
            """)

    def connect(self):
        db = sqlite3.connect(self.path, isolation_level=None)
        db.row_factory = sqlite3.Row
        db.execute("PRAGMA secure_delete=ON")
        return db

    def identity(self):
        user = self.read("self")["user"]["open_id"]
        if not user:
            raise ReadError("self")
        return user, digest(self.read.profile + "\0" + user)

    def discover(self, user, start, now):
        params = dict(participant_ids=user, start=start.isoformat(timespec="seconds"),
                      end=now.isoformat(timespec="seconds"), page_size="30")
        pages, seen = set(), set()
        while True:
            page = self.read("search", **params)
            for item in page["items"] or []:
                if item["id"] not in seen:
                    seen.add(item["id"])
                    yield item["id"]
            if not page.get("has_more"):
                return
            token = page["page_token"]
            if not token or token in pages:
                raise ReadError("search")
            pages.add(token)
            params["page_token"] = token

    def document(self, token, recent):
        if not token:
            return ""
        doc = self.read("document", doc=token, doc_format="markdown")["document"]
        if recent and doc.get("revision_id") is not None:
            check = self.read("document", doc=token, doc_format="markdown")["document"]
            if check.get("revision_id") != doc["revision_id"]:
                return ""
        return doc["content"].strip()

    def collect(self, db, owner, mid, now, manual):
        key = str(uuid.uuid5(uuid.NAMESPACE_URL, "feishu-meeting-notes/" + mid))
        row = db.execute("SELECT * FROM meetings WHERE id=? AND owner=?", (key, owner)).fetchone()
        if row and (row["status"] in ("ready", "expired") or
                    (not manual and row["status"] == "no_notes")):
            return "cached"
        meeting = self.read("detail", meeting_ids=mid)["meetings"][0]
        if meeting["meeting_id"] != mid:
            raise ReadError("detail")
        title = meeting["topic"]
        if not selected(title, self.cfg) or not meeting.get("end_time"):
            return "skipped"
        start, end = map(timestamp, (meeting["start_time"], meeting["end_time"]))
        age = now - datetime.fromisoformat(end)
        if age < timedelta():
            return "skipped"
        parts = {"note_doc_token": "", "verbatim_doc_token": ""}
        status = "waiting" if age < timedelta(hours=1) else "no_notes"
        if meeting.get("note_id"):
            try:
                note = self.read("note", note_id=meeting["note_id"])["note"]
            except ReadError:
                status = "read_failed"
            else:
                status = "pending"
                for field in parts:
                    try:
                        parts[field] = self.document(note.get(field), age < timedelta(hours=1))
                    except ReadError:
                        status = "read_failed"

        # Merge under the SQLite write lock. A late result cannot replace a
        # completed snapshot or restore an expired transcript.
        notes = parts["note_doc_token"]
        transcript = parts["verbatim_doc_token"]
        if notes and transcript:
            status = "ready"
        with db:
            db.execute("BEGIN IMMEDIATE")
            changed = db.execute("""
                INSERT INTO meetings(id,owner,title,started,ended,status,notes,transcript)
                VALUES(?,?,?,?,?,?,?,?)
                ON CONFLICT(owner,id) DO UPDATE SET
                    status=CASE
                        WHEN (excluded.notes!='' OR meetings.notes!='')
                         AND (excluded.transcript!='' OR meetings.transcript!='') THEN 'ready'
                        WHEN excluded.status IN ('waiting','no_notes')
                         AND (meetings.notes!='' OR meetings.transcript!='') THEN 'pending'
                        ELSE excluded.status END,
                    title=excluded.title,
                    notes=coalesce(nullif(excluded.notes,''),meetings.notes),
                    transcript=coalesce(nullif(excluded.transcript,''),meetings.transcript)
                WHERE meetings.status NOT IN ('ready','expired')
            """, (key, owner, title, start, end, status, notes, transcript))
            if not changed.rowcount:
                return "cached"
            return db.execute("SELECT status FROM meetings WHERE owner=? AND id=?",
                              (owner, key)).fetchone()[0]

    def publish(self, db, owner, counts):
        # Hold a separate process lock from receipt lookup through acknowledgement.
        # Keep the database writable while the Hub handles the RPC.
        lock_path = self.path.with_suffix(".publish.lock")
        with os.fdopen(os.open(lock_path, os.O_WRONLY | os.O_CREAT, 0o600), "w") as lock:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                counts["errors"] += 1
                return
            self.publish_locked(db, owner, counts)

    def publish_locked(self, db, owner, counts):
        keys = db.execute("SELECT id FROM meetings WHERE owner=? AND notes!=''", (owner,)).fetchall()
        for key in keys:
            row = db.execute("SELECT id,title,started,ended,notes,published FROM meetings "
                             "WHERE owner=? AND id=?", (owner, key[0])).fetchone()
            if not selected(row["title"], self.cfg):
                continue
            body = summary(row["notes"])
            if not body:
                counts["unsupported"] += 1
                continue
            payload = dict(id=row["id"], started_at=row["started"], ended_at=row["ended"],
                           title=row["title"], minutes=dict(markdown=body))
            checksum = digest(json.dumps(payload))
            if row["published"] == checksum:
                continue
            try:
                self.put(payload)
            except ReadError:
                counts["errors"] += 1
                continue
            db.execute("UPDATE meetings SET published=? WHERE id=? AND owner=?", (checksum, row["id"], owner))
            counts["published"] += 1

    def queue_manual(self):
        # Requests coalesce within a CLI profile. A new ticket cannot be
        # acknowledged by a scan that was already running when it arrived.
        with closing(self.connect()) as db:
            db.execute("INSERT OR REPLACE INTO manual_scans VALUES(?,?)",
                       (self.queue_key, uuid.uuid4().hex))

    def scan(self, manual=False):
        if manual:
            self.queue_manual()
        now = datetime.now().astimezone()
        with closing(self.connect()) as db:
            ticket = db.execute("SELECT ticket FROM manual_scans WHERE profile=?",
                                (self.queue_key,)).fetchone()
            db.execute("UPDATE meetings SET transcript='',status='expired' WHERE transcript!='' "
                       "AND julianday(ended)<julianday('now','-90 days')")
            user, owner = self.identity()
            scope = digest(owner + json.dumps(self.cfg, sort_keys=True))
            last = db.execute("SELECT completed FROM scans WHERE scope=?", (scope,)).fetchone()
            days = self.cfg.get("days", 3)
            start = now - timedelta(days=days)
            if last and not ticket:
                # Overlap catches late indexing. Revisit older unfinished rows too.
                boundary = datetime.fromtimestamp(last[0]).astimezone() - timedelta(days=1)
                pending = db.execute("SELECT min(started) FROM meetings WHERE owner=? "
                                     "AND status IN ('pending','waiting','read_failed')", (owner,)).fetchone()[0]
                if pending:
                    boundary = min(boundary, datetime.fromisoformat(pending) - timedelta(minutes=1))
                start = max(start, boundary)
            counts = dict(errors=0, published=0, unsupported=0)
            for mid in self.discover(user, start, now):
                try:
                    state = self.collect(db, owner, mid, now, bool(ticket))
                except (ReadError, IndexError, KeyError, ValueError):
                    state = "errors"
                counts[state] = counts.get(state, 0) + 1
            if self.cfg.get("knowledge") is True:
                self.publish(db, owner, counts)
            if not counts["errors"] and not counts.get("read_failed"):
                # A failed manual scan keeps its full window and bypasses
                # negative cache entries on the next poll, including on restart.
                with db:
                    db.execute("BEGIN IMMEDIATE")
                    db.execute("""INSERT INTO scans VALUES(?,?,?)
                                  ON CONFLICT(scope) DO UPDATE SET
                                      completed=excluded.completed,report=excluded.report
                                  WHERE excluded.completed>=scans.completed""",
                               (scope, int(now.timestamp()), json.dumps(counts)))
                    if ticket:
                        db.execute("DELETE FROM manual_scans WHERE profile=? AND ticket=?",
                                   (self.queue_key, ticket[0]))
            return counts

    def query(self, op, args):
        _, owner = self.identity()
        offset = args.get("offset", 0)
        if type(offset) is not int or not 0 <= offset <= 10**9:
            raise ValueError()
        with closing(self.connect()) as db:
            if op in ("get", "transcript"):
                row = db.execute("SELECT * FROM meetings WHERE owner=? AND id=?",
                                 (owner, args["id"])).fetchone()
                if not row or not selected(row["title"], self.cfg):
                    return dict(status="not_found")
                text = row["notes" if op == "get" else "transcript"]
                end = offset + 4000
                return dict(status=row["status"], content=text[offset:end],
                            next=end if end < len(text) else None)
            keyword = args["query"].strip().casefold() if op == "search" else ""
            if op == "search" and not keyword:
                raise ValueError()
            result = []
            for row in db.execute("SELECT id,title,started,status,transcript FROM meetings "
                                  "WHERE owner=? ORDER BY started DESC,id", (owner,)):
                if not selected(row["title"], self.cfg):
                    continue
                if keyword and keyword not in row["transcript"].casefold():
                    continue
                if offset:
                    offset -= 1
                    continue
                result.append({k: row[k] for k in ("id", "title", "started", "status")})
                if len(result) == 21:
                    break
            return dict(items=result[:20], next=args.get("offset", 0) + 20 if len(result) > 20 else None)
