#!/usr/bin/env python3
"""A PR that changes Persona Core says why (#14916; CONTRIBUTING.md "Changing Persona Core"):

    scripts/hooks/core-change-check.py [--strict] [--require-core-owner-approval] [--snapshot <file>] [--files-from <file>] <PR number>

Reads the PR's changed files, labels, description, and (when requested) reviews through the GitHub CLI (merge-pr.sh passes
the changed files of the exact head it verified with --files-from, so they cannot differ from what it merges). Persona Core
has no UI: the check covers tier `core` of schema/core-paths.txt only (the server core, the clients' headless code, the
foundation interfaces). A PR that changes only the default panel (the clients' interface code), modules, docs or tests
passes untouched. In advisory mode (default) this reports touched tier-core files and guidance with exit 0. In `--strict`
mode (used by `ma-merge`, #39442), a non-test tier-core change exits 1 when the `core-change` label or a substantive
`## Why this must change the core` section is missing, and with `--require-core-owner-approval` also exits 1 unless a
non-author, non-bot Core owner from `.github/CODEOWNERS` has a current `APPROVED` review. Exit 0 = ok, 1 = blocked,
2 = could not read the PR.

The PR text is data: it is only searched, never run. scripts/hooks/merge-pr.sh and `ma-merge` call this before merging.
"""
import json
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "test"))
import core_paths  # noqa: E402

LABEL = "core-change"
HEADING = "## Why this must change the core"
LISTED = 20
PLACEHOLDER = re.compile(r"(|n/?a|none|nothing|no|tbd|todo|to do|-+|\.+|…|x|\?+|<[^>]*>|\[[^\]]*\])[.!]?", re.I)
CODEOWNERS_BEGIN = "# BEGIN persona-core"
CODEOWNERS_END = "# END persona-core"
OWNER_HANDLE = re.compile(r"@([A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?)")

# Extension-first triage (#34326). The check stays advisory (#17195): these questions guide the human reviewer and the PR author,
# they are not parsed into a hard gate. They mirror the PR template and docs/extensions/extensions.md "Extension admission".
TRIAGE_LADDER = (
    "triage ladder, first fit wins: (1) standalone extension under top-level extensions/<id>/ "
    "(published to github:nwverse/persona-extensions), the default for every new vertical feature; "
    "(2) thinnest generic or explicitly experimental Core seam with the business still in extensions/<id>/; "
    "(3) bundled server/extensions/<id>, only for a hard offline-first / startup-before-install / existing-install migration constraint "
    "with Core approval and a builtin_standard entry; (4) Persona Core change."
)
CORE_REASON_QUESTIONS = (
    "Q1 Why can this not be a standalone extension under top-level extensions/<id>/ using the existing extension points and scopes?",
    "Q2 Why can it not be split into a minimal generic Core seam (an experimental single-domain seam is allowed) plus the business logic in an extension?",
    "Q3 Confirm the change does not hardcode one channel, one vendor or one vertical workflow into Core; name the domain-neutral capability.",
)
GUIDANCE = "\n".join(
    ["Extension-first triage (#34326): the `## Why this must change the core` answer should address all three falsifiable questions.",
     "  " + TRIAGE_LADDER]
    + ["  " + question for question in CORE_REASON_QUESTIONS]
)


def reason(body):
    """The first real line of the `## Why this must change the core` section, or None.

    Fenced code is tracked on its own: a fence delimiter is never content and never a heading, and while a fence is open
    no line is a heading, so a `# comment` in quoted code neither ends the section nor opens another one."""
    text = re.sub(r"<!--.*?-->", "", body or "", flags=re.S)
    fence, in_section = None, False
    for line in text.splitlines():
        stripped = line.strip()
        opening = re.match(r"(`{3,}|~{3,})", stripped)
        if fence:
            if opening and stripped[0] == fence[0] and len(opening.group(1)) >= len(fence) and stripped == opening.group(1):
                fence = None  # the closing delimiter
            elif in_section and stripped:
                return stripped  # code in the section is still an explanation
            continue
        if opening:
            fence = opening.group(1)
            continue
        if re.match(r"#{1,6}\s", stripped):
            if in_section:
                return None
            in_section = stripped == HEADING
            continue
        if in_section and stripped and not PLACEHOLDER.fullmatch(re.sub(r"^[-*>]\s*", "", stripped)):
            return stripped
    return None


def load_core_owners(path=None):
    """Individual GitHub logins listed inside the generated persona-core block of .github/CODEOWNERS (lowercased)."""
    target = Path(path) if path else ROOT / ".github" / "CODEOWNERS"
    in_block, owners = False, set()
    for line in target.read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if stripped.startswith(CODEOWNERS_BEGIN):
            in_block = True
            continue
        if stripped.startswith(CODEOWNERS_END):
            break
        if not in_block or not stripped or stripped.startswith("#"):
            continue
        for token in stripped.split()[1:]:
            if "/" in token:
                continue  # skip org/team handles; only individual reviewer logins are matched directly
            match = OWNER_HANDLE.fullmatch(token)
            if match:
                owners.add(match.group(1).lower())
    return frozenset(owners)


def has_core_owner_approval(reviews, core_owners, author=None):
    """True when at least one non-author, non-bot Core owner's latest decisive review state is APPROVED."""
    if not core_owners:
        return False
    owner_set = {o.lower() for o in core_owners}
    author_login = (author or "").lower()
    latest = {}
    for review in reviews or ():
        user = review.get("author") or review.get("user") or {}
        login = (user.get("login") or "").lower() if isinstance(user, dict) else ""
        if not login or login == author_login or login.endswith("[bot]"):
            continue
        state = (review.get("state") or "").upper()
        if state in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED"):
            latest[login] = state
    return any(login in owner_set and state == "APPROVED" for login, state in latest.items())


def evaluate(files, labels, body, *, strict=False, require_owner_approval=False, core_owners=None, reviews=None, author=None):
    """(ok, message) for a PR with these changed files (renames: both names), label names and description.

    Default mode is advisory (#17195): `ok` stays True for visibility.
    In `strict=True` mode (#39442, used by `ma-merge`), missing `core-change` label, missing substantive
    `## Why this must change the core` reason, or (when `require_owner_approval=True`) missing non-author/non-bot
    Core owner approval returns `ok=False`."""
    touched = core_paths.core_files(files)
    if not touched:
        return True, "core-change-check: no tier-core path changed (panel, module, docs and test changes are free); nothing to add"
    missing = []
    if LABEL not in labels:
        missing.append(f"the label `{LABEL}`")
    if reason(body) is None:
        missing.append(f"a `{HEADING}` section")
    if require_owner_approval:
        owners = load_core_owners() if core_owners is None else core_owners
        if not has_core_owner_approval(reviews, owners, author=author):
            missing.append("an `APPROVED` review from a Core owner (excluding the PR author and bots)")
    shown = "\n".join(f"  {p}" for p in touched[:LISTED])
    more = f"\n  … and {len(touched) - LISTED} more" if len(touched) > LISTED else ""
    listing = f"{len(touched)} tier-core file{'s' * (len(touched) != 1)} changed (tier core of schema/core-paths.txt):\n{shown}{more}"
    if missing:
        if strict:
            return False, ("core-change-check: blocked in strict mode (#39442); this PR changes Persona Core (tier core: no UI) "
                           "and is missing: " + "; ".join(missing) + ".\n" + listing + "\n" + GUIDANCE)
        return True, ("core-change-check: this PR changes Persona Core (tier core: no UI); it gets strict Core review "
                      "(#17195) and does not need a label to merge. For visibility you may still add: "
                      + "; ".join(missing) + ".\n" + listing + "\n" + GUIDANCE)
    return True, "core-change-check: core change with label and reason.\n" + listing + "\n" + GUIDANCE


def gh(*args):
    return subprocess.run(["gh", *args], check=True, capture_output=True, encoding="utf-8").stdout


def read_files(path):
    """Changed paths from a file of NUL-separated names (`git diff --no-renames --name-only -z`: a rename lists both names)."""
    return [n for n in Path(path).read_bytes().decode("utf-8", "surrogateescape").split("\0") if n]


def read_pr(number, snapshot=None, files_from=None, include_reviews=False):
    """(files, label names, body, reviews, author); labels, body, reviews and author from the snapshot file when given.
    The files come from files_from (merge-pr.sh: the diff of the exact head it verified) or else the PR's files API, which
    follows the PR if it moves."""
    repo = gh("repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner").strip()
    if snapshot:
        meta = json.loads(Path(snapshot).read_text(encoding="utf-8"))
    else:
        fields = "labels,body,reviews,author" if include_reviews else "labels,body"
        meta = json.loads(gh("pr", "view", number, "--json", fields))
    author_obj = meta.get("author") or {}
    author = author_obj.get("login") if isinstance(author_obj, dict) else None
    reviews = meta.get("reviews") or []
    if files_from:
        return read_files(files_from), [l["name"] for l in meta.get("labels") or []], meta.get("body") or "", reviews, author
    files = []
    pages = gh("api", "--paginate", f"repos/{repo}/pulls/{number}/files?per_page=100", "--jq",
               '.[] | [.filename, (.previous_filename // "")] | @tsv')
    for row in pages.splitlines():
        for name in row.split("\t"):
            if name and name not in files:
                files.append(name)
    return files, [l["name"] for l in meta.get("labels") or []], meta.get("body") or "", reviews, author


def main(argv):
    args, snapshot, files_from = argv[1:], None, None
    strict, require_owner_approval = False, False
    while args and args[0].startswith("--"):
        flag = args[0]
        if flag == "--strict":
            strict = True
            args = args[1:]
        elif flag == "--require-core-owner-approval":
            strict = True
            require_owner_approval = True
            args = args[1:]
        elif flag in ("--snapshot", "--files-from") and len(args) > 1:
            if flag == "--snapshot":
                snapshot = args[1]
            else:
                files_from = args[1]
            args = args[2:]
        else:
            break
    if len(args) != 1 or not args[0].isdigit():
        print("usage: scripts/hooks/core-change-check.py [--strict] [--require-core-owner-approval] "
              "[--snapshot <pr view json file>] [--files-from <NUL-separated names>] <PR number>", file=sys.stderr)
        return 2
    try:
        files, labels, body, reviews, author = read_pr(args[0], snapshot, files_from, include_reviews=require_owner_approval)
    except (subprocess.CalledProcessError, ValueError, OSError) as e:
        print(f"core-change-check: could not read PR #{args[0]}: {e}", file=sys.stderr)
        return 2
    ok, message = evaluate(files, labels, body, strict=strict, require_owner_approval=require_owner_approval,
                           reviews=reviews, author=author)
    print(message, file=sys.stderr if not ok else sys.stdout)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
