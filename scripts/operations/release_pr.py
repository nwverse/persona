#!/usr/bin/env python3
"""Coordinate an explicit release PR and its immutable GitHub Actions publication.

The pull request verifies a proposed merge commit without release credentials. A
merged release PR is the only new publication input: the protected workflow
resolves its version and exact merge result, creates the immutable tag once, and
publishes verified artifacts to that tag. Ordinary PR merges do nothing here.
"""
from __future__ import annotations

import argparse
import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
from urllib.parse import urlencode

SHA = re.compile(r"[0-9a-f]{40}\Z")
STABLE = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\Z")
BETA = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta\.([1-9][0-9]*)\Z")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")
RELEASE_TITLE = re.compile(r"^release(?:\([^)]*\))?:\s+")
TITLE_VERSION = re.compile(r"^release(?:\([^)]*\))?:\s+v?(\d+\.\d+\.\d+(?:-beta\.\d+)?)\s*$", re.I)
DARWIN_CLI_ARCHIVES = frozenset(
    f"{program}-darwin-{arch}.gz"
    for program in ("personad", "persona-node", "persona-link", "persona-hub", "persona-manager")
    for arch in ("amd64", "arm64")
)
DARWIN_REBIND_ALLOWED = DARWIN_CLI_ARCHIVES | frozenset({"SHA256SUMS", "latest.json"})


class ReleaseError(ValueError):
    """A safe-to-report release identity or authorization failure."""


def validate_identity(repository, commit):
    if not REPOSITORY.fullmatch(repository) or not SHA.fullmatch(commit):
        raise ReleaseError("a public owner/repository and full merge commit are required")


def _reserved_tag(value):
    if not isinstance(value, str):
        return ""
    cleaned = re.sub(r"-r[1-9][0-9]*\Z", "", value.strip())
    if not cleaned:
        return ""
    return cleaned if cleaned.startswith("v") else "v" + cleaned


def release_title(title, beta):
    if not isinstance(title, str) or not RELEASE_TITLE.match(title):
        raise ReleaseError("release PR title must start with release:")
    match = TITLE_VERSION.fullmatch(title.strip())
    if not match:
        raise ReleaseError("release PR title must name exactly vX.Y.Z or vX.Y.Z-beta.N")
    version = match[1]
    tag = "v" + version
    is_beta = bool(BETA.fullmatch(tag))
    is_stable = bool(STABLE.fullmatch(tag))
    if not (is_beta or is_stable):
        raise ReleaseError("release PR title must name exactly vX.Y.Z or vX.Y.Z-beta.N")
    if is_beta != beta:
        raise ReleaseError("release PR version and selected channel differ")
    return version


def verify_pr(pr, repository, beta, merged=False, commit=None):
    if not isinstance(pr, dict):
        raise ReleaseError("release PR metadata is missing")
    if pr.get("state") != ("MERGED" if merged else "OPEN") or pr.get("isDraft") is not False:
        raise ReleaseError("release PR must be open and non-draft" if not merged else "release PR must be merged and non-draft")
    head_oid = pr.get("headRefOid")
    if pr.get("baseRefName") != "main" or not isinstance(head_oid, str) or not SHA.fullmatch(head_oid):
        raise ReleaseError("release PR must target main")
    head_repo = pr.get("headRepository") or {}
    if head_repo.get("nameWithOwner") != repository:
        raise ReleaseError("a release PR must originate in the protected repository, not a fork")
    if (pr.get("author") or {}).get("login") != "chyroc":
        raise ReleaseError("only the administrator's release PR can publish")
    if merged and (pr.get("mergeCommit") or {}).get("oid") != commit:
        raise ReleaseError("main's merge result does not belong to this release PR")
    return release_title(pr.get("title", ""), beta)


def tags(repository, runner=subprocess.check_output):
    output = runner(["git", "ls-remote", "--tags", "https://github.com/" + repository + ".git", "refs/tags/v*"],
                    text=True, timeout=120)
    result = {}
    for line in output.splitlines():
        object_id, ref = line.split("\t", 1)
        if ref.startswith("refs/tags/") and SHA.fullmatch(object_id):
            result[ref.removeprefix("refs/tags/")] = object_id
    return result


def stable_parts(tag):
    match = STABLE.fullmatch(tag)
    if not match:
        raise ReleaseError("expected a stable semantic version")
    return tuple(map(int, match.groups()))


def next_version(repository, beta, requested="", runner=subprocess.check_output, stable_tag="", reserved=()):
    known = tags(repository, runner)
    if not beta:
        # A stable release is a deliberate PR decision: feature commits bump minor, fix-only commits bump patch.
        # Never silently reuse the current stable tag or guess that an unchanged tree needs another release.
        if not STABLE.fullmatch("v" + requested):
            raise ReleaseError("a stable release PR must request an explicit vX.Y.Z version")
        reserved_stable = {tag for value in reserved if STABLE.fullmatch(tag := _reserved_tag(value))}
        if "v" + requested in known or "v" + requested in reserved_stable:
            raise ReleaseError("version already exists; choose a new immutable release PR version")
        return requested
    stable = []
    if stable_tag:
        base = stable_parts(stable_tag)
    else:
        for tag in known:
            match = STABLE.fullmatch(tag)
            if match:
                stable.append(tuple(map(int, match.groups())))
        if not stable:
            raise ReleaseError("no existing stable release version was found")
        base = max(stable)
    if beta:
        # An orphaned release-PR branch also reserves its version. Its previous failed source must never be
        # overwritten with a different main commit, even while no immutable tag exists for it yet.
        reserved_beta = {tag for value in reserved if BETA.fullmatch(tag := _reserved_tag(value))}
        used = {int(match.group(4)) for tag in (*known, *reserved_beta) if (match := BETA.fullmatch(tag))}
        number = max(used, default=0) + 1
        # An orphan may be newer than the latest tag, so its next number may already be reserved too.
        while number in used:
            number += 1
        version = "%d.%d.%d-beta.%d" % (*base, number)
    else:
        raise ReleaseError("version already exists; choose a new immutable release PR version")
    return version


def feature_subject(subject):
    if re.match(r"(?:feat|feature)(?:\([^)]*\))?!?\s*:", subject, re.IGNORECASE):
        return True
    # Some client features use an imperative subject without Conventional Commits. Only recognize an
    # explicit addition, not every imperative verb: "Fix", "Test" and "Document" remain patch changes.
    if re.match(r"add(?:s|ed)?\s+\S", subject, re.IGNORECASE):
        return True
    client = re.match(r"(?:android|ios|iphone|ipad|watch|watchos|web|desktop)(?:\([^)]*\))?:\s+(.+)", subject, re.IGNORECASE)
    if not client:
        return False
    # Platform-qualified features also use imperative nouns: "saved prompts" or "location sharing".
    action = client.group(1).split(None, 1)[0].lower().rstrip("s")
    return action in {"add", "support", "enable", "introduce", "implement", "save", "saved"}


def stable_version(stable_tag, subjects):
    major, minor, patch = stable_parts(stable_tag)
    if any(feature_subject(subject) for subject in subjects):
        return "%d.%d.0" % (major, minor + 1)
    return "%d.%d.%d" % (major, minor, patch + 1)


def scheduled_bridge(policy):
    """Mirror ValidateReleaseTransition's conditions for an ordinary release."""
    if policy["min_client_protocol"] > 0 or policy["min_app_build"] > 0:
        return "required"
    for track in (policy["hub"], policy["manager"]):
        if track["read"][0] > 1 or track["write"][0] > 1 or track["from"] > 0:
            return "required"
    return "none"


def required_bridge_core(candidate_tag, subjects, recommended_bridge):
    """Return a release core strictly newer than the required-bridge anchor.

    ValidateReleaseTransition requires the release (and the beta that precedes
    it) to sort after the pinned anchor; a prerelease of the anchor's own core
    sorts below that stable. The GitHub Latest pointer can lag an already
    published anchor, so one bump from the latest stable may still land at or
    below the anchor. Keep a candidate that already clears it; otherwise bump
    from the authoritative anchor instead of the stale pointer.
    """
    anchor = stable_parts("v" + recommended_bridge.removeprefix("v"))
    candidate = stable_parts(candidate_tag)
    if candidate > anchor:
        return "%d.%d.%d" % candidate
    return stable_version("v%d.%d.%d" % anchor, subjects)


def schedule_version(repository, channel, stable_tag, commit, previous_commit, subjects, reserved=(),
                     *, bridge="none", recommended_bridge=""):
    if not isinstance(commit, str) or not SHA.fullmatch(commit):
        raise ReleaseError("the scheduler requires a full main commit")
    if channel == "beta":
        if previous_commit == commit:
            return None
        if bridge == "required":
            # The beta shares the upcoming stable core, which must clear the anchor.
            stable_tag = "v" + required_bridge_core(stable_tag, subjects, recommended_bridge)
        return next_version(repository, True, stable_tag=stable_tag, reserved=reserved)
    if channel != "release":
        raise ReleaseError("schedule channel must be release or beta")
    if previous_commit == commit:
        return None
    core = stable_version(stable_tag, subjects)
    if bridge == "required":
        core = required_bridge_core("v" + core, subjects, recommended_bridge)
    return next_version(repository, False, core, reserved=reserved)


def next_build(current_build):
    if type(current_build) is not int or not 0 <= current_build < 999999999999:
        raise ReleaseError("current release build is invalid")
    candidate = current_build + 1
    now = int(subprocess.check_output(["date", "-u", "+%Y%m%d%H%M"], text=True, encoding="utf-8").strip())
    return max(candidate, now)


POLICY_PATH = "server/internal/upgrade/testdata/release-policy.json"
LEDGER_PATH = "server/internal/upgrade/testdata/release-ledger.json"
# The last stable release before snapshots. Verified against this tag's proto.go,
# migration_ledger.go, hub-preflight.json, candidate.go and published latest.json.
BOOTSTRAP = ("v0.19.0", "9fdd0189e4931a000a808bb9ed9d6662b8710d01")
BOOTSTRAP_POLICY = {
    "schema": 1, "protocol": 1, "min_client_protocol": 0, "min_app_build": 0,
    "hub": {"read": [1, 2], "write": [1, 2], "from": 0},
    "manager": {"read": [1, 1], "write": [1, 1], "from": 0},
    "recommended_bridge": "",
}


def tag_commit(repository, tag):
    refs = tags(repository, subprocess.check_output)
    return refs.get(tag + "^{}", refs.get(tag))


def source_file(repository, commit, path, gh="gh"):
    validate_identity(repository, commit)
    data = subprocess.check_output([gh, "api", f"repos/{repository}/contents/{path}?ref={commit}"],
                                   text=True, timeout=60, encoding="utf-8")
    return base64.b64decode(json.loads(data)["content"])


def snapshot(repository, commit, gh="gh"):
    return source_file(repository, commit, POLICY_PATH, gh)


def latest_tag(repository, gh="gh"):
    latest = json.loads(subprocess.check_output(
        [gh, "api", f"repos/{repository}/releases/latest"], text=True, timeout=60, encoding="utf-8"))
    tag = latest["tag_name"]
    if latest["prerelease"] or latest["draft"] or not STABLE.fullmatch(tag):
        raise ReleaseError("Latest is not a published stable release")
    return tag


BASELINE_DISAGREEMENT = "Latest manifest disagrees with its stable tag"
APPLE_TAG_DELTA_PREFIXES = ("apple/",)
APPLE_TAG_DELTA_MAX_COMMITS = 250
APPLE_TAG_DELTA_MAX_FILES = 300


def _is_strict_int(value):
    return isinstance(value, int) and not isinstance(value, bool)


def _is_allowlisted_tag_delta_path(path, prefixes=APPLE_TAG_DELTA_PREFIXES):
    if not isinstance(path, str) or not path or "\\" in path:
        return False
    if any(ord(ch) < 0x20 or 0x7F <= ord(ch) <= 0x9F for ch in path):
        return False
    parts = path.split("/")
    if any(part in ("", ".", "..") for part in parts):
        return False
    return any(path.startswith(prefix) for prefix in prefixes)


def _is_allowlisted_tag_delta(repository, manifest_commit, tag_sha, gh="gh"):
    if (not isinstance(repository, str) or not REPOSITORY.fullmatch(repository)
            or not isinstance(manifest_commit, str) or not SHA.fullmatch(manifest_commit)
            or not isinstance(tag_sha, str) or not SHA.fullmatch(tag_sha)):
        return False
    try:
        output = subprocess.check_output(
            [gh, "api", f"repos/{repository}/compare/{manifest_commit}...{tag_sha}"],
            text=True, timeout=60, encoding="utf-8",
        )
        compare = json.loads(output)
    except (subprocess.SubprocessError, OSError, ValueError):
        return False
    if not isinstance(compare, dict) or compare.get("status") != "ahead":
        return False
    behind_by = compare.get("behind_by")
    ahead_by = compare.get("ahead_by")
    if not _is_strict_int(behind_by) or behind_by != 0:
        return False
    if not _is_strict_int(ahead_by) or not (0 < ahead_by <= APPLE_TAG_DELTA_MAX_COMMITS):
        return False
    files = compare.get("files")
    if not isinstance(files, list) or not (0 < len(files) < APPLE_TAG_DELTA_MAX_FILES):
        return False
    for entry in files:
        if not isinstance(entry, dict):
            return False
        if not _is_allowlisted_tag_delta_path(entry.get("filename")):
            return False
        previous = entry.get("previous_filename")
        if entry.get("status") in ("renamed", "copied") and previous is None:
            return False
        if "previous_filename" in entry and previous is not None:
            if not _is_allowlisted_tag_delta_path(previous):
                return False
    return True


def stable_baseline(repository, gh="gh"):
    tag = latest_tag(repository, gh)
    commit = tag_commit(repository, tag)
    if not commit:
        raise ReleaseError("stable tag is missing")
    manifest = json.loads(subprocess.check_output(
        [gh, "release", "download", tag, "--repo", repository, "--pattern", "latest.json", "--output", "-"],
        text=True, timeout=120, encoding="utf-8"))
    if not isinstance(manifest, dict) or (manifest.get("version"), manifest.get("channel")) != (tag[1:], "release"):
        raise ReleaseError(BASELINE_DISAGREEMENT)
    manifest_commit = manifest.get("commit")
    if manifest_commit == commit:
        if repository == "nwverse/persona" and (tag, commit) == BOOTSTRAP:
            raw = (json.dumps(BOOTSTRAP_POLICY, indent=2) + "\n").encode()
        else:
            raw = snapshot(repository, commit, gh)
        return tag, commit, raw
    if not _is_allowlisted_tag_delta(repository, manifest_commit, commit, gh=gh):
        raise ReleaseError(BASELINE_DISAGREEMENT)
    try:
        raw = snapshot(repository, commit, gh)
        manifest_raw = snapshot(repository, manifest_commit, gh)
    except (ReleaseError, subprocess.SubprocessError, OSError, ValueError, KeyError, TypeError) as error:
        raise ReleaseError(BASELINE_DISAGREEMENT) from error
    if raw != manifest_raw:
        raise ReleaseError(BASELINE_DISAGREEMENT)
    return tag, commit, raw


def check_ledger_baseline(repository, commit, gh="gh"):
    """Reject a beta whose source would be checked against an outdated stable policy.

    A beta plan has no previous_stable, so ValidateReleaseTransition falls back to the
    last verified entry of the ledger embedded in the beta's own source commit.
    """
    recorded = json.loads(source_file(repository, commit, LEDGER_PATH, gh))["verified"][-1]["tag"]
    latest = latest_tag(repository, gh)
    if stable_parts(recorded) < stable_parts(latest):
        raise ReleaseError(
            f"the release ledger at {commit} ends at {recorded}, but the latest stable release is {latest}; "
            f"append every stable release after {recorded} to {LEDGER_PATH} from its tagged commit, merge that to main, "
            'then cut the beta from a commit that contains it (docs/operations/release.md, "Release-policy ledger gate")')


def baseline_record(tag, commit, raw):
    return {"tag": tag, "commit": commit, "policy": "previous-policy.json",
            "sha256": hashlib.sha256(raw).hexdigest()}


def check_baseline(plan, gh="gh"):
    if plan["channel"] == "release" and plan.get("previous_stable") != baseline_record(
            *stable_baseline(plan["repository"], gh)):
        raise ReleaseError("stable baseline changed; revalidate the release plan")


def bridge_role(descriptor, default=None):
    role = descriptor.get("bridge", default)
    if role not in ("none", "self", "required") or (role == "self" and descriptor["channel"] != "release"):
        raise ReleaseError("invalid or missing release bridge role")
    return role


SUPERSEDES_ENTRY = re.compile(r"([0-9A-Za-z._-]+)=([0-9a-f]{40})\Z")
STABLE_VERSION = re.compile(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\Z")
DEFAULT_SUPERSEDES_LOOKBACK = 10
CONTINUITY_SOURCE_PATH = "server/internal/update/continuity.go"
CHERRY_PICK_TRAILER = re.compile(r"\(cherry picked from commit ([0-9a-f]{40})\)", re.I)


def normalize_supersedes_entry(entry):
    """Parse a version=commit string or manifest pin object into canonical (X.Y.Z, sha)."""
    if isinstance(entry, str):
        match = SUPERSEDES_ENTRY.fullmatch(entry.strip())
        if not match:
            raise ReleaseError("invalid supersedes entry (expected stable version=full commit)")
        raw_version, raw_commit = match.group(1), match.group(2)
    elif isinstance(entry, dict):
        raw_version = entry.get("version")
        raw_commit = entry.get("commit")
        if not isinstance(raw_version, str) or not isinstance(raw_commit, str):
            raise ReleaseError("invalid supersedes manifest entry (expected version and commit strings)")
        raw_version = raw_version.strip()
        raw_commit = raw_commit.strip().lower()
        if not SHA.fullmatch(raw_commit):
            raise ReleaseError("invalid supersedes manifest entry (expected full 40-hex commit)")
    else:
        raise ReleaseError("invalid supersedes entry")
    number = raw_version[1:] if raw_version.startswith("v") else raw_version
    if not STABLE_VERSION.fullmatch(number):
        raise ReleaseError("supersedes version must be stable X.Y.Z")
    return number, raw_commit.lower()


def format_supersedes_entry(version, commit):
    number, sha = normalize_supersedes_entry(f"{version}={commit.lower()}")
    return f"{number}={sha}"


def supersedes_set(entries):
    if not entries:
        return set()
    result = set()
    for entry in entries:
        number, sha = normalize_supersedes_entry(entry)
        result.add((stable_parts("v" + number), sha))
    return result


def validate_supersedes(value, channel, version, *, commit=None):
    """Validate the optional verified off-main pin list in a release descriptor.

    Empty/absent means the default strict ancestry path. Pins are preserved
    verbatim; the Go release tooling performs the same semantic checks.
    """
    if value is None:
        return []
    if not isinstance(value, list) or not all(isinstance(item, str) for item in value):
        raise ReleaseError("supersedes must be a list of version=commit strings")
    if channel != "release":
        raise ReleaseError("supersedes is only valid for stable releases")
    candidate_match = STABLE_VERSION.fullmatch(version)
    if not candidate_match:
        raise ReleaseError("supersedes requires a stable release version")
    candidate = tuple(int(part) for part in candidate_match.groups())
    candidate_commit = commit.lower() if isinstance(commit, str) and SHA.fullmatch(commit.lower()) else None
    seen_commits = set()
    seen_versions = set()
    for item in value:
        match = SUPERSEDES_ENTRY.fullmatch(item)
        if not match:
            raise ReleaseError("invalid supersedes entry (expected stable version=full commit)")
        pin_version, pin_commit = match.group(1), match.group(2)
        number = pin_version[1:] if pin_version.startswith("v") else pin_version
        if not STABLE_VERSION.fullmatch(number):
            raise ReleaseError("supersedes version must be stable X.Y.Z")
        triple = tuple(int(part) for part in number.split("."))
        if triple >= candidate:
            raise ReleaseError("supersedes pin must be older than the release version")
        if candidate_commit is not None and pin_commit.lower() == candidate_commit:
            raise ReleaseError("supersedes pin must not equal the release commit itself")
        if pin_commit in seen_commits or number in seen_versions:
            raise ReleaseError("duplicate supersedes pin")
        seen_commits.add(pin_commit)
        seen_versions.add(number)
    return value


def verify_manifest_supersedes(manifest, expected_supersedes):
    """Verify a manifest's supersedes array is well-formed and contains every expected pin."""
    if not isinstance(manifest, dict):
        raise ReleaseError("manifest must be a JSON object")
    channel = manifest.get("channel") or "release"
    version = manifest.get("version") or ""
    commit = manifest.get("commit") or ""
    raw_pins = manifest.get("supersedes")
    if raw_pins is None:
        manifest_entries = []
    elif isinstance(raw_pins, list):
        manifest_entries = []
        for pin in raw_pins:
            number, sha = normalize_supersedes_entry(pin)
            manifest_entries.append(f"{number}={sha}")
        validate_supersedes(manifest_entries, channel, version, commit=commit)
    else:
        raise ReleaseError("manifest supersedes must be a list of pin objects")
    expected = list(expected_supersedes or [])
    if not expected:
        return manifest_entries
    validate_supersedes(expected, channel, version, commit=commit)
    actual_by_commit = {}
    for entry in manifest_entries:
        number, sha = normalize_supersedes_entry(entry)
        actual_by_commit[sha] = stable_parts("v" + number)
    missing = []
    for spec in expected:
        number, sha = normalize_supersedes_entry(spec)
        got = actual_by_commit.get(sha)
        if got != stable_parts("v" + number):
            missing.append(f"{number}={sha}")
    if missing:
        raise ReleaseError(
            "manifest latest.json is missing required supersedes pin(s): " + ", ".join(missing)
        )
    return manifest_entries


def published_stable_releases(repository, target_version, *, limit=DEFAULT_SUPERSEDES_LOOKBACK,
                              gh="gh", runner=subprocess.check_output):
    """Return up to limit published stable releases strictly older than target_version, newest first."""
    if not REPOSITORY.fullmatch(repository):
        raise ReleaseError("a public owner/repository is required")
    if not STABLE_VERSION.fullmatch(target_version):
        raise ReleaseError("stable release version X.Y.Z is required")
    if type(limit) is not int or limit < 1:
        raise ReleaseError("supersedes lookback limit must be a positive integer")
    target_parts = stable_parts("v" + target_version)
    raw = runner(
        [gh, "release", "list", "--repo", repository, "--exclude-drafts", "--exclude-pre-releases",
         "--limit", "100", "--json", "tagName"],
        text=True, timeout=60, encoding="utf-8",
    )
    items = json.loads(raw)
    if not isinstance(items, list):
        raise ReleaseError("GitHub release list payload must be a JSON array")
    older_tags = []
    seen = set()
    for item in items:
        if not isinstance(item, dict):
            continue
        tag = item.get("tagName")
        if isinstance(tag, str) and STABLE.fullmatch(tag) and tag not in seen:
            parts = stable_parts(tag)
            if parts < target_parts:
                seen.add(tag)
                older_tags.append((parts, tag))
    older_tags.sort(reverse=True)
    selected_tags = [tag for _, tag in older_tags[:limit]]
    if not selected_tags:
        return []
    remote_refs = tags(repository, runner=runner)
    resolved = []
    for tag in selected_tags:
        commit = remote_refs.get(tag + "^{}", remote_refs.get(tag))
        if not commit or not SHA.fullmatch(commit):
            raise ReleaseError(f"published stable release {tag} has no resolvable remote git tag")
        resolved.append((tag, commit))
    return resolved


def previous_manifest_supersedes(repository, tag, *, gh="gh", runner=subprocess.check_output):
    """Read optional supersedes pins carried by a published stable release's latest.json.

    Only a confirmed absent latest.json asset returns []; authentication, rate-limit,
    network, or server errors fail closed so inherited pins are never silently dropped.
    """
    if not tag or not STABLE.fullmatch(tag):
        return []
    kwargs = {"text": True, "timeout": 120, "encoding": "utf-8"}
    if runner is subprocess.check_output:
        kwargs["stderr"] = subprocess.PIPE
    try:
        raw = runner(
            [gh, "release", "download", tag, "--repo", repository, "--pattern", "latest.json", "--output", "-"],
            **kwargs,
        )
    except subprocess.CalledProcessError as exc:
        detail = ((exc.stderr or "") + "\n" + (exc.output or "")).strip()
        if re.search(r"no assets match|asset .* not found", detail, re.I):
            return []
        raise ReleaseError(
            f"could not read latest.json from published release {tag}: {detail or f'exit {exc.returncode}'}"
        ) from exc
    try:
        manifest = json.loads(raw)
    except ValueError as exc:
        raise ReleaseError(f"published release {tag} latest.json is not valid JSON") from exc
    if not isinstance(manifest, dict):
        raise ReleaseError(f"published release {tag} latest.json must be a JSON object")
    pins = manifest.get("supersedes")
    if not pins:
        return []
    if not isinstance(pins, list):
        raise ReleaseError(f"published release {tag} latest.json has invalid supersedes field")
    entries = []
    for pin in pins:
        number, sha = normalize_supersedes_entry(pin)
        entries.append(f"{number}={sha}")
    return entries


def _git_run(args, *, cwd=None, runner=subprocess.run, input_bytes=None):
    return runner(
        ["git", *args],
        cwd=cwd,
        input=input_bytes,
        capture_output=True,
        text=input_bytes is None,
        timeout=120,
    )


def _ensure_commit_present(commit, repository="", *, cwd=None, runner=subprocess.run):
    check = _git_run(["rev-parse", "--verify", "--quiet", f"{commit}^{{commit}}"], cwd=cwd, runner=runner)
    if check.returncode == 0 and (check.stdout or "").strip() == commit:
        return
    if repository and REPOSITORY.fullmatch(repository):
        fetched = _git_run(
            ["fetch", "--no-tags", "https://github.com/" + repository + ".git", commit],
            cwd=cwd, runner=runner,
        )
        if fetched.returncode == 0:
            again = _git_run(["rev-parse", "--verify", "--quiet", f"{commit}^{{commit}}"], cwd=cwd, runner=runner)
            if again.returncode == 0 and (again.stdout or "").strip() == commit:
                return
    raise ReleaseError(f"commit {commit} is not present in the local git repository")


def _tree_has_path(commit, rel_path, *, cwd=None, runner=subprocess.run):
    res = _git_run(["ls-tree", commit, "--", rel_path], cwd=cwd, runner=runner)
    return res.returncode == 0 and bool((res.stdout or "").strip())


def _commit_files(commit, *, cwd=None, runner=subprocess.run):
    res = _git_run(["diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "--root", commit],
                   cwd=cwd, runner=runner)
    if res.returncode != 0:
        raise ReleaseError(f"could not inspect files changed by commit {commit[:12]}")
    return {line.strip() for line in (res.stdout or "").splitlines() if line.strip()}


def _patch_id_u0(commit, *, reverse=False, cwd=None, runner=subprocess.run):
    parent = _git_run(["rev-parse", "--verify", "--quiet", f"{commit}^"], cwd=cwd, runner=runner)
    if parent.returncode != 0:
        return None
    diff_args = ["git", "diff", "-U0", "--no-renames"]
    if reverse:
        diff_args.extend([commit, f"{commit}^"])
    else:
        diff_args.extend([f"{commit}^", commit])
    diff_res = runner(diff_args, cwd=cwd, capture_output=True, timeout=120)
    if diff_res.returncode != 0 or not diff_res.stdout:
        return None
    pid_res = runner(["git", "patch-id", "--stable"], cwd=cwd, input=diff_res.stdout,
                     capture_output=True, timeout=120)
    if pid_res.returncode != 0:
        return None
    first = (pid_res.stdout.decode("utf-8", errors="replace").strip().splitlines() or [""])[0]
    parts = first.split()
    return parts[0] if parts and SHA.fullmatch(parts[0]) else None


def _patch_applies_to_target(commit, target_commit, files, *, reverse=True, zero_context_ws=False,
                             cwd=None, runner=subprocess.run):
    parent = _git_run(["rev-parse", "--verify", "--quiet", f"{commit}^"], cwd=cwd, runner=runner)
    if parent.returncode != 0:
        return False
    diff_args = ["git", "diff", "--no-renames"]
    if zero_context_ws:
        diff_args.append("-U0")
    else:
        diff_args.append("--binary")
    diff_args.extend([f"{commit}^", commit])
    patch_res = runner(diff_args, cwd=cwd, capture_output=True, timeout=120)
    if patch_res.returncode != 0 or not patch_res.stdout:
        return False
    with tempfile.TemporaryDirectory(prefix="persona-supersedes-check-") as tmp:
        root = Path(tmp)
        for rel in sorted(files):
            rel_path = Path(rel)
            if rel_path.is_absolute() or ".." in rel_path.parts:
                return False
            blob = runner(
                ["git", "show", f"{target_commit}:{rel}"],
                cwd=cwd, capture_output=True, timeout=120,
            )
            if blob.returncode != 0:
                continue
            dest = root / rel_path
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(blob.stdout)
        apply_args = ["git", "apply", "--check"]
        if reverse:
            apply_args.append("--reverse")
        if zero_context_ws:
            apply_args.extend(["--ignore-space-change", "--unidiff-zero"])
        apply_args.append("-")
        applied = runner(apply_args, cwd=root, input=patch_res.stdout, capture_output=True, timeout=120)
        return applied.returncode == 0


def _patch_reverse_applies(commit, target_commit, files, *, cwd=None, runner=subprocess.run):
    return (
        _patch_applies_to_target(commit, target_commit, files, reverse=True, zero_context_ws=False,
                                 cwd=cwd, runner=runner)
        or _patch_applies_to_target(commit, target_commit, files, reverse=True, zero_context_ws=True,
                                    cwd=cwd, runner=runner)
    )


def _was_reverted_in_target(commit, merge_base, target_commit, files, *, cwd=None, runner=subprocess.run):
    """Return True if commit's change was reverted or cleanly un-applied on the path to target_commit."""
    commit_pid = _patch_id_u0(commit, cwd=cwd, runner=runner)
    if commit_pid is None:
        return False
    rev_res = _git_run(
        ["rev-list", "--no-merges", f"{merge_base}..{target_commit}", "--", *sorted(files)],
        cwd=cwd, runner=runner,
    )
    if rev_res.returncode != 0:
        return False
    for sha in (line.strip() for line in (rev_res.stdout or "").splitlines() if line.strip()):
        if _patch_id_u0(sha, reverse=True, cwd=cwd, runner=runner) == commit_pid:
            return True
    # If the original patch forward-applies cleanly onto target_commit's current tree (and does not
    # reverse-apply), the target tree no longer carries the fix.
    if (
        not _patch_reverse_applies(commit, target_commit, files, cwd=cwd, runner=runner)
        and _patch_applies_to_target(commit, target_commit, files, reverse=False, zero_context_ws=False,
                                     cwd=cwd, runner=runner)
    ):
        return True
    return False


def _commit_equivalently_incorporated(commit, pin_commit, merge_base, target_commit, cherry_equivalent, *,
                                      cwd=None, runner=subprocess.run):
    """Verify via objective Git evidence that off-main commit is already represented in target_commit."""
    files = _commit_files(commit, cwd=cwd, runner=runner)
    if not files:
        return True
    if commit in cherry_equivalent:
        return not _was_reverted_in_target(commit, merge_base, target_commit, files, cwd=cwd, runner=runner)
    same_tree = _git_run(["diff", "--quiet", pin_commit, target_commit, "--", *sorted(files)],
                         cwd=cwd, runner=runner)
    if same_tree.returncode == 0:
        return True
    if _patch_reverse_applies(commit, target_commit, files, cwd=cwd, runner=runner):
        return True
    body_res = _git_run(["log", "-1", "--format=%B", commit], cwd=cwd, runner=runner)
    if body_res.returncode == 0:
        commit_pid = _patch_id_u0(commit, cwd=cwd, runner=runner)
        for match in CHERRY_PICK_TRAILER.finditer(body_res.stdout or ""):
            source_sha = match.group(1).lower()
            anc = _git_run(["merge-base", "--is-ancestor", source_sha, target_commit], cwd=cwd, runner=runner)
            if anc.returncode != 0:
                continue
            source_pid = _patch_id_u0(source_sha, cwd=cwd, runner=runner)
            if commit_pid is not None and source_pid == commit_pid:
                if _patch_reverse_applies(source_sha, target_commit, files, cwd=cwd, runner=runner):
                    return True
    return False


def discover_required_supersedes(repository, target_version, target_commit, *,
                                 releases=None, inherited_supersedes=(), explicit_supersedes=(),
                                 lookback=DEFAULT_SUPERSEDES_LOOKBACK, cwd=None, gh="gh",
                                 git_runner=subprocess.run, output_runner=subprocess.check_output):
    """Discover and verify recent off-main published stable pins that target_commit continues.

    Scans recent published stable releases older than target_version plus any pins
    carried forward from the previous stable manifest so stranded off-main releases
    (such as v0.30.0 after v0.31.0 omitted supersedes) are recovered across generations.
    Off-main commits must be objectively verified as equivalently incorporated into
    target_commit unless explicitly attested in explicit_supersedes; otherwise this
    fails closed with diagnostics.
    """
    if not STABLE_VERSION.fullmatch(target_version):
        raise ReleaseError("supersedes discovery requires a stable release version X.Y.Z")
    validate_identity(repository, target_commit)
    target_parts = stable_parts("v" + target_version)
    explicit_list = validate_supersedes(list(explicit_supersedes or []), "release", target_version, commit=target_commit)
    explicit_pairs = supersedes_set(explicit_list)

    if releases is None:
        candidates = published_stable_releases(repository, target_version, limit=lookback, gh=gh, runner=output_runner)
    else:
        filtered = []
        seen = set()
        for tag, pin_commit in releases:
            if not (isinstance(tag, str) and STABLE.fullmatch(tag) and isinstance(pin_commit, str) and SHA.fullmatch(pin_commit)):
                raise ReleaseError(f"invalid stable release entry: {(tag, pin_commit)!r}")
            parts = stable_parts(tag)
            if parts < target_parts and tag not in seen:
                seen.add(tag)
                filtered.append((parts, tag, pin_commit))
        filtered.sort(reverse=True)
        candidates = [(tag, pin_commit) for _, tag, pin_commit in filtered[:lookback]]

    seen_tags = {tag for tag, _ in candidates}
    seen_commits = {sha.lower() for _, sha in candidates}
    for spec in (inherited_supersedes or ()):
        number, sha = normalize_supersedes_entry(spec)
        tag = "v" + number
        if stable_parts(tag) < target_parts and sha != target_commit.lower():
            if tag not in seen_tags and sha not in seen_commits:
                seen_tags.add(tag)
                seen_commits.add(sha)
                candidates.append((tag, sha))

    if not candidates:
        return []

    _ensure_commit_present(target_commit, repository, cwd=cwd, runner=git_runner)
    target_has_continuity = _tree_has_path(target_commit, CONTINUITY_SOURCE_PATH, cwd=cwd, runner=git_runner)

    required = []
    required_commits = set()
    unverified = []
    for tag, pin_commit in candidates:
        pin_sha = pin_commit.lower()
        if pin_sha == target_commit.lower() or pin_sha in required_commits:
            continue
        _ensure_commit_present(pin_sha, repository, cwd=cwd, runner=git_runner)
        anc = _git_run(["merge-base", "--is-ancestor", pin_sha, target_commit], cwd=cwd, runner=git_runner)
        if anc.returncode == 0:
            continue
        if anc.returncode != 1:
            raise ReleaseError(f"cannot determine git ancestry between {tag} ({pin_sha[:12]}) and {target_commit[:12]}")
        if target_has_continuity and not _tree_has_path(pin_sha, CONTINUITY_SOURCE_PATH, cwd=cwd, runner=git_runner):
            continue
        number = tag[1:]
        pair = (stable_parts(tag), pin_sha)
        mb = _git_run(["merge-base", pin_sha, target_commit], cwd=cwd, runner=git_runner)
        merge_base = (mb.stdout or "").strip() if mb.returncode == 0 else ""
        if mb.returncode != 0 or not SHA.fullmatch(merge_base) or merge_base == target_commit:
            if pair in explicit_pairs:
                required_commits.add(pin_sha)
                required.append((stable_parts(tag), f"{number}={pin_sha}"))
            else:
                unverified.append(f"{tag} ({pin_sha[:12]}): no forward common history with {target_commit[:12]}")
            continue
        rev_res = _git_run(["rev-list", "--no-merges", "--reverse", f"{target_commit}..{pin_sha}"],
                           cwd=cwd, runner=git_runner)
        if rev_res.returncode != 0:
            raise ReleaseError(f"cannot enumerate off-main commits for {tag} ({pin_sha[:12]})")
        off_main = [line.strip() for line in (rev_res.stdout or "").splitlines() if line.strip()]
        cherry_res = _git_run(["cherry", target_commit, pin_sha], cwd=cwd, runner=git_runner)
        cherry_equivalent = set()
        if cherry_res.returncode == 0:
            for line in (cherry_res.stdout or "").splitlines():
                if line.startswith("- "):
                    cherry_equivalent.add(line[2:].strip())
        missing_commits = [
            sha for sha in off_main
            if not _commit_equivalently_incorporated(sha, pin_sha, merge_base, target_commit, cherry_equivalent,
                                                     cwd=cwd, runner=git_runner)
        ]
        if not missing_commits or pair in explicit_pairs:
            required_commits.add(pin_sha)
            required.append((stable_parts(tag), f"{number}={pin_sha}"))
        else:
            short = ", ".join(sha[:12] for sha in missing_commits)
            unverified.append(f"{tag} ({pin_sha[:12]}): off-main commit(s) not verified in {target_commit[:12]}: {short}")

    if unverified:
        raise ReleaseError(
            "off-main published stable release(s) have unverified commits relative to "
            f"{target_commit[:12]}: {'; '.join(unverified)}; merge/cherry-pick the missing change(s) "
            "into the release source or explicitly attest the pin(s) in supersedes after review"
        )
    required.sort(key=lambda item: item[0])
    return [entry for _, entry in required]


def merge_supersedes(required, explicit=(), *, version, commit=None):
    """Combine discovered required pins with any additional valid explicit pins."""
    merged = {}
    for item in (*list(required or []), *list(explicit or [])):
        number, sha = normalize_supersedes_entry(item)
        key = stable_parts("v" + number)
        existing = merged.get(key)
        if existing is not None and existing != (number, sha):
            raise ReleaseError(f"conflicting supersedes pins for version {number}")
        merged[key] = (number, sha)
    ordered = [f"{number}={sha}" for _, (number, sha) in sorted(merged.items())]
    return validate_supersedes(ordered, "release", version, commit=commit)


def verify_required_supersedes(declared, required, *, version, channel="release", commit=None,
                               context="stable release"):
    """Fail closed when a stable release omits any required off-main supersedes pin."""
    validated = validate_supersedes(declared, channel, version, commit=commit)
    if channel != "release" or not required:
        return validated
    declared_pairs = supersedes_set(validated)
    missing = []
    for spec in required:
        number, sha = normalize_supersedes_entry(spec)
        if (stable_parts("v" + number), sha) not in declared_pairs:
            missing.append(f"{number}={sha}")
    if missing:
        raise ReleaseError(
            f"{context} is missing required supersedes pin(s) for off-main published stable release(s): "
            + ", ".join(missing)
            + "; add them to supersedes so hubs running those releases can auto-update"
        )
    return validated


def _resolve_required_supersedes_for_repo(repository, version, commit, *, explicit_supersedes=(),
                                          lookback=DEFAULT_SUPERSEDES_LOOKBACK, cwd=None, gh="gh",
                                          git_runner=subprocess.run, output_runner=subprocess.check_output):
    releases = published_stable_releases(repository, version, limit=lookback, gh=gh, runner=output_runner)
    inherited = previous_manifest_supersedes(repository, releases[0][0], gh=gh, runner=output_runner) if releases else []
    return discover_required_supersedes(
        repository,
        version,
        commit,
        releases=releases,
        inherited_supersedes=inherited,
        explicit_supersedes=explicit_supersedes,
        lookback=lookback,
        cwd=cwd,
        gh=gh,
        git_runner=git_runner,
        output_runner=output_runner,
    )


def publication_plan(path, repository, descriptor, build, pr, merge, head, gh="gh"):
    commit, version, channel = descriptor["commit"], descriptor["version"], descriptor["channel"]
    role = bridge_role(descriptor)
    supersedes = validate_supersedes(descriptor.get("supersedes"), channel, version, commit=commit)
    validate_identity(repository, merge)
    validate_identity(repository, head)
    plan = write_plan(path, repository, channel, version, commit, pr, merge, build, head,
                      supersedes=supersedes)
    plan["bridge"] = role
    plan["changelog"] = descriptor.get("notes", "")
    if not isinstance(plan["changelog"], str):
        raise ReleaseError("release notes must be text")
    plan["policy_sha256"] = hashlib.sha256(snapshot(repository, commit, gh)).hexdigest()
    if channel == "release":
        tag, previous, raw = stable_baseline(repository, gh)
        plan["previous_stable"] = baseline_record(tag, previous, raw)
        (path.parent / plan["previous_stable"]["policy"]).write_bytes(raw)
    else:
        check_ledger_baseline(repository, commit, gh)
    path.write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def standalone_plan(path, repository, tag, commit, build, root, gh="gh", *, enforce_supersedes=False):
    """A standalone tag has no merge descriptor. Its version file supplies the explicit role."""
    channel = "beta" if BETA.fullmatch(tag) else "release"
    if not (BETA.fullmatch(tag) or STABLE.fullmatch(tag)) or tag_commit(repository, tag) != commit:
        raise ReleaseError("standalone plan requires an exact immutable version tag")
    descriptor = root / ".github/release-prs" / (tag[1:] + ".json")
    if descriptor.is_file():
        data = json.loads(descriptor.read_text(encoding="utf-8"))
        data.setdefault("bridge", "none")
        if (data["version"], data["channel"], data.get("commit", commit)) != (tag[1:], channel, commit):
            raise ReleaseError("standalone release descriptor conflicts with the tag")
    elif channel == "beta":
        data = {"version": tag[1:], "channel": channel, "bridge": "none"}
    else:
        raise ReleaseError("standalone stable tag lacks an explicit release descriptor")
    if enforce_supersedes and channel == "release":
        declared = validate_supersedes(data.get("supersedes"), channel, tag[1:], commit=commit)
        required = _resolve_required_supersedes_for_repo(
            repository, tag[1:], commit, explicit_supersedes=declared, cwd=root, gh=gh,
        )
        verify_required_supersedes(declared, required, version=tag[1:], channel=channel, commit=commit,
                                   context=f"standalone release descriptor for {tag}")
    return publication_plan(path, repository, dict(data, commit=commit), build, 0, commit, commit, gh)


def dispatch_version(version):
    """Validate a bare X.Y.Z or X.Y.Z-beta.N dispatch input and derive its channel."""
    if not isinstance(version, str):
        raise ReleaseError("version must be text")
    tag = "v" + version
    if STABLE.fullmatch(tag):
        return version, "release"
    if BETA.fullmatch(tag):
        return version, "beta"
    raise ReleaseError("version must be a stable X.Y.Z or a beta X.Y.Z-beta.N")


def _parse_supersedes_args(values):
    items = []
    for raw in values or ():
        if not isinstance(raw, str):
            raise ReleaseError("supersedes entries must be strings")
        for token in re.split(r"[\s,;]+", raw.strip()):
            if token:
                items.append(token)
    return items


def dispatch_plan(path, repository, version, commit, build, root, *, bridge="auto", gh="gh",
                  supersedes=None, enforce_supersedes=False):
    """Plan an independent CLI/Web dispatch whose tag does not exist yet.

    A committed ``.github/release-prs/<version>.json`` descriptor is authoritative for the
    exact source and bridge role; ``auto`` (the workflow default) adopts that role and an
    explicit bridge must agree with it. Without a descriptor ``auto`` falls back to
    ``none``. The plan is built by publication_plan so every dispatch keeps the same
    policy snapshot, baseline and notes contract as release PRs.
    """
    if bridge == "auto":
        bridge = ""
    version, channel = dispatch_version(version)
    validate_identity(repository, commit)
    explicit = _parse_supersedes_args(supersedes)
    if explicit:
        validate_supersedes(explicit, channel, version, commit=commit)
    descriptor_path = Path(root) / ".github" / "release-prs" / (version + ".json")
    raw = _read_descriptor(descriptor_path)
    if raw is None:
        role = bridge_role({"channel": channel, "bridge": bridge or "none"})
        descriptor = {"version": version, "channel": channel, "commit": commit, "bridge": role}
        if enforce_supersedes and channel == "release":
            required = _resolve_required_supersedes_for_repo(
                repository, version, commit, explicit_supersedes=explicit, cwd=root, gh=gh,
            )
            merged = merge_supersedes(required, explicit, version=version, commit=commit)
            if merged:
                descriptor["supersedes"] = merged
        elif explicit:
            descriptor["supersedes"] = explicit
    else:
        descriptor = json.loads(raw)
        if not isinstance(descriptor, dict):
            raise ReleaseError("release target descriptor must be a JSON object")
        if descriptor.get("version") != version or descriptor.get("channel") != channel:
            raise ReleaseError("dispatch descriptor does not match the requested version and channel")
        pinned = descriptor.get("commit")
        if not isinstance(pinned, str) or not SHA.fullmatch(pinned):
            raise ReleaseError("dispatch descriptor must name a full 40-character commit SHA")
        if pinned != commit:
            raise ReleaseError("dispatch descriptor commit differs from the dispatch source")
        role = bridge_role(descriptor, default="none")
        if bridge and bridge != role:
            raise ReleaseError("explicit bridge conflicts with the release descriptor bridge")
        descriptor["bridge"] = role
        declared = validate_supersedes(descriptor.get("supersedes"), channel, version, commit=commit)
        if explicit and supersedes_set(explicit) != supersedes_set(declared):
            raise ReleaseError("explicit supersedes conflicts with the release descriptor supersedes")
        if enforce_supersedes and channel == "release":
            required = _resolve_required_supersedes_for_repo(
                repository, version, commit, explicit_supersedes=declared, cwd=root, gh=gh,
            )
            verify_required_supersedes(declared, required, version=version, channel=channel, commit=commit,
                                       context=f"dispatch descriptor for v{version}")
    return publication_plan(path, repository, descriptor, build, 0, commit, commit, gh)


def write_plan(path, repository, channel, version, commit, pr_number, merge_commit, build=None,
               source_commit="", supersedes=None):
    validate_identity(repository, commit)
    if source_commit and not SHA.fullmatch(source_commit):
        raise ReleaseError("release PR source head must be a full commit")
    if channel not in ("release", "beta"):
        raise ReleaseError("channel must be release or beta")
    tag = "v" + version
    if not ((channel == "beta" and BETA.fullmatch(tag)) or (channel == "release" and STABLE.fullmatch(tag))):
        raise ReleaseError("version and channel differ")
    if build is None:
        # The administrator chooses a previously unused build number through the protected release workflow.
        # A wall-clock minute is not unique across squash merges, and an older/newer commit must not share TestFlight's
        # build number. Retries keep this plan's number rather than minting another one from the current minute.
        raise ReleaseError("release plan requires an explicit unused build number")
    if type(build) is not int or not re.fullmatch(r"[0-9]{12}", str(build)):
        raise ReleaseError("release build must be a UTC twelve-digit number")
    data = {"schema": 1, "repository": repository, "channel": channel, "version": version,
            "tag": tag, "commit": commit, "build": build, "pr": pr_number,
            "merge_commit": merge_commit, "source_commit": source_commit or commit, "artifacts": []}
    if supersedes:
        data["supersedes"] = list(supersedes)
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
    return data


def load_plan(path, repository, channel, commit):
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    if (not isinstance(data, dict) or data.get("schema") != 1 or data.get("repository") != repository
            or data.get("channel") != channel or data.get("commit") != commit):
        raise ReleaseError("release plan does not belong to this exact merge result")
    if not isinstance(data.get("version"), str) or "v" + data["version"] != data.get("tag"):
        raise ReleaseError("release plan version and tag differ")
    if channel == "beta" and not BETA.fullmatch(data["tag"]):
        raise ReleaseError("release plan is not an immutable beta")
    if channel == "release" and not STABLE.fullmatch(data["tag"]):
        raise ReleaseError("release plan is not an immutable stable version")
    if type(data.get("build")) is not int or not re.fullmatch(r"[0-9]{12}", str(data["build"])):
        raise ReleaseError("release plan has no valid build number")
    if not isinstance(data.get("artifacts"), list):
        raise ReleaseError("release plan artifact list is invalid")
    return data


def verify_merged_pr(pr, repository, channel, commit, actor):
    if actor != "chyroc":
        raise ReleaseError("only the administrator can authorize publication")
    if not isinstance(pr, dict) or pr.get("state") != "MERGED" or pr.get("isDraft") is not False:
        raise ReleaseError("only a merged non-draft release PR can publish")
    if pr.get("baseRefName") != "main" or (pr.get("headRepository") or {}).get("nameWithOwner") != repository:
        raise ReleaseError("release PR source or target is not the protected main repository")
    if (pr.get("author") or {}).get("login") != "chyroc":
        raise ReleaseError("release PR author must be the administrator")
    merged_by = (pr.get("mergedBy") or {}).get("login")
    if merged_by != "chyroc":
        raise ReleaseError("the verified release workflow must merge with the administrator's protected token")
    version = release_title(pr.get("title", ""), channel == "beta")
    if (pr.get("mergeCommit") or {}).get("oid") != commit:
        raise ReleaseError("the merged commit differs from the release plan")
    return version


def verify_plan_digest(path, expected):
    if hashlib.sha256(path.read_bytes()).hexdigest() != expected:
        raise ReleaseError("downloaded plan differs from the verified run")
    plan = json.loads(path.read_text(encoding="utf-8"))
    if plan["channel"] == "release":
        previous = plan["previous_stable"]
        if (previous["policy"] != "previous-policy.json" or
                hashlib.sha256((path.parent / previous["policy"]).read_bytes()).hexdigest() != previous["sha256"]):
            raise ReleaseError("previous stable policy differs from the verified plan")


def ensure_tag(plan, gh="gh"):
    repository, tag, commit = plan["repository"], plan["tag"], plan["commit"]
    existing = tag_commit(repository, tag)
    if existing and existing != commit:
        raise ReleaseError("tag identifies another source; refusing to move or replace it")
    if plan["channel"] == "release":
        validate_supersedes(plan.get("supersedes"), "release", plan.get("version", tag[1:]), commit=commit)
    if plan["channel"] == "release" and (not existing or latest_tag(repository, gh) != tag):
        check_baseline(plan, gh)
    if not existing:
        # The administrator token creates a tag push, which starts release.yml.
        api = [gh, "api", "--method", "POST"]
        endpoint = f"repos/{repository}/git/"
        obj = json.loads(subprocess.check_output(
            [*api, endpoint + "tags", "-f", "tag=" + tag, "-f", "message=Persona " + tag,
             "-f", "object=" + commit, "-f", "type=commit"], text=True, timeout=60, encoding="utf-8"))
        subprocess.run([*api, endpoint + "refs", "-f", "ref=refs/tags/" + tag, "-f", "sha=" + obj["sha"]],
                       check=True, timeout=60)
    if tag_commit(repository, tag) != commit:
        raise ReleaseError("remote tag does not resolve to the verified target")


def release_body(body, notes, pr):
    """Validate ownership even when no signing credentials are installed."""
    marker = f"release-pr: {pr}" if pr else ""
    owner = re.compile(r"release-pr\s*:", re.I)
    if owner.search(notes):
        raise ReleaseError("ownership must not appear in manifest notes")
    if owner.search(body):
        lines = body.splitlines()
        if not pr or len(owner.findall(body)) != 1 or lines[-1] != marker:
            raise ReleaseError("conflicting or malformed release PR ownership")
        body = "\n".join(lines[:-1])
    if pr:
        body = body.rstrip()
    notes = notes.rstrip()
    if notes and body != notes and not body.startswith(notes + "\n\n"):
        if body and notes.endswith("\n\n" + body):
            body = notes
        else:
            body = "\n\n".join(filter(None, (notes, body)))
    return "\n\n".join(filter(None, (body, marker)))


def read_body(repository, tag, gh="gh"):
    body = json.loads(subprocess.check_output(
        [gh, "release", "view", tag, "--repo", repository, "--json", "body"], text=True, timeout=60, encoding="utf-8"))["body"] or ""
    return body.replace("\r\n", "\n").rstrip("\n")


def finalize_body(plan, directory, gh="gh", *, manifest_path=None):
    repository, tag = plan["repository"], plan["tag"]
    manifest = (manifest_path or directory / "downloads/latest.json").read_bytes()
    remote = subprocess.check_output([gh, "release", "download", tag, "--repo", repository,
                                      "--pattern", "latest.json", "--output", "-"], timeout=120)
    if remote != manifest or tag_commit(repository, tag) != plan["commit"]:
        raise ReleaseError("release tag or immutable manifest changed")
    body = read_body(repository, tag, gh)
    expected = release_body(body, json.loads(manifest).get("notes", ""), plan["pr"])
    if body != expected:
        path = directory / "body.md"
        path.write_text(expected, encoding="utf-8")
        subprocess.run([gh, "release", "edit", tag, "--repo", repository, "--latest=false", "--notes-file", str(path)],
                       check=True, timeout=60)
    if read_body(repository, tag, gh) != expected:
        raise ReleaseError("published release notes differ from the verified body")


def sha256_stream(stream):
    digest = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
    return digest.hexdigest()


def check_manifest_bytes(directory, item):
    if not isinstance(item, dict):
        raise ReleaseError("a release download's manifest entry is invalid")
    name = item.get("name")
    size = item.get("size")
    if (not isinstance(name, str) or not name or name in (".", "..")
            or "/" in name or "\\" in name or Path(name).name != name):
        raise ReleaseError("a release download's name is invalid")
    path = directory / name
    if (path.is_symlink() or not path.is_file()
            or type(size) is not int or path.stat().st_size != size):
        raise ReleaseError("a release download's size differs from its manifest")
    with path.open("rb") as stream:
        if sha256_stream(stream) != item.get("sha256"):
            raise ReleaseError("a release download's archive digest differs from its manifest")
    with path.open("rb") as stream:
        with gzip.open(stream, "rb") as unpacked:
            if sha256_stream(unpacked) != item.get("binary_sha256"):
                raise ReleaseError("a release download's executable digest differs from its manifest")


DEPLOYED_COMMITS_NAME = "deployed-commits.txt"
DEPLOYED_COMMITS_HEADER = "# persona deployed commits v1"
MAX_DEPLOYED_COMMITS_BYTES = 8 << 20


def check_deployed_commits(directory, commit, manifest, sums=None):
    path = directory / DEPLOYED_COMMITS_NAME
    if not path.is_file() or path.is_symlink():
        raise ReleaseError("deployed-commits.txt is missing or not a regular file")
    raw = path.read_bytes()
    if not raw or len(raw) > MAX_DEPLOYED_COMMITS_BYTES:
        raise ReleaseError("deployed-commits.txt has an invalid size")
    try:
        lines = raw.decode("utf-8", errors="strict").splitlines()
    except UnicodeDecodeError as error:
        raise ReleaseError("deployed-commits.txt is not valid UTF-8") from error
    if not lines or lines[0].strip() != DEPLOYED_COMMITS_HEADER:
        raise ReleaseError("deployed-commits.txt is missing its header")
    repo = ""
    head = ""
    for line in lines[1:]:
        stripped = line.strip()
        if not stripped:
            continue
        if stripped.startswith("#"):
            rest = stripped[1:].strip()
            if rest.startswith("repo:"):
                repo = rest[len("repo:"):].strip()
            continue
        candidate = stripped.split(" ", 1)[0].lower()
        if SHA.fullmatch(candidate):
            head = candidate
            break
    if not repo or not head:
        raise ReleaseError("deployed-commits.txt is missing its repository or commit history")
    if head != commit.lower():
        raise ReleaseError("deployed-commits.txt head commit does not match the release commit")
    digest = hashlib.sha256(raw).hexdigest()
    item = manifest.get("deployed_commits")
    if not isinstance(item, dict) or item.get("name") != DEPLOYED_COMMITS_NAME:
        raise ReleaseError("the release manifest is missing a valid deployed_commits entry")
    if item.get("served", "") != "" or item.get("binary_sha256", "") != "":
        raise ReleaseError("deployed_commits manifest entry has unexpected served or binary_sha256 field")
    if type(item.get("size")) is not int or item.get("size") != len(raw) or item.get("sha256") != digest:
        raise ReleaseError("deployed-commits.txt differs from its manifest entry")
    if sums is not None and sums.get(DEPLOYED_COMMITS_NAME) != digest:
        raise ReleaseError("SHA256SUMS digest mismatch for " + DEPLOYED_COMMITS_NAME)
    return digest


def bind_cli_web(plan_path, directory):
    plan = json.loads(Path(plan_path).read_text(encoding="utf-8"))
    directory = Path(directory)
    for name in ("install.sh", "VERSION", "SHA256SUMS", "latest.json", DEPLOYED_COMMITS_NAME):
        path = directory / name
        if not path.is_file() or path.is_symlink() or path.stat().st_size == 0:
            raise ReleaseError("a required release bootstrap file is missing, empty or not a regular file: " + name)
    manifest = json.loads((directory / "latest.json").read_text(encoding="utf-8"))
    if (manifest.get("version") != plan.get("version") or manifest.get("commit") != plan.get("commit")
            or manifest.get("build") != plan.get("build") or manifest.get("channel", "release") != plan.get("channel")):
        raise ReleaseError("the built manifest is not the release PR's exact version, source, build and channel")
    verify_manifest_supersedes(manifest, plan.get("supersedes"))
    sums = _parse_sha256sums((directory / "SHA256SUMS").read_text(encoding="utf-8"))
    check_deployed_commits(directory, plan["commit"], manifest, sums)
    artifacts = []
    for path in sorted(directory.iterdir()):
        if path.is_symlink():
            raise ReleaseError("release downloads must contain only regular files: " + path.name)
        if not path.is_file():
            continue
        artifacts.append({"name": path.name, "path": str(path), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()})
    names = {item["name"] for item in artifacts}
    if not artifacts or len(names) != len(artifacts):
        raise ReleaseError("release downloads are empty or have duplicate names")
    by_name = {item["name"]: item["sha256"] for item in artifacts}
    expected_checksummed = {name for name in names if name.endswith(".gz") or name == DEPLOYED_COMMITS_NAME}
    if set(sums) != expected_checksummed:
        raise ReleaseError("SHA256SUMS entries do not match the release archives and deployed-commits.txt")
    for name, expected_sum in sums.items():
        if by_name.get(name) != expected_sum:
            raise ReleaseError("SHA256SUMS digest mismatch for " + name)
    for group in ("files", "links"):
        for item in manifest.get(group, {}).values():
            if item.get("name") not in names:
                raise ReleaseError("the release manifest names a download absent from the verified artifacts")
            check_manifest_bytes(directory, item)
    for group in ("programs", "nodes", "helpers"):
        for platforms in manifest.get(group, {}).values():
            for item in platforms.values():
                if item.get("name") not in names:
                    raise ReleaseError("the release manifest names a node/helper absent from the verified artifacts")
                check_manifest_bytes(directory, item)
    plan["notes"] = manifest.get("notes", "")
    plan["artifacts"] = artifacts
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def _read_descriptor(path):
    try:
        mode = path.lstat().st_mode
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(mode):
        raise ReleaseError("release target descriptor must be a regular file")
    return path.read_bytes()


def release_descriptor(version, channel, merge_commit, plan_dir=".github/release-prs", *, read=_read_descriptor):
    """Only a confirmed absent descriptor binds a legacy release directly to the merge."""
    if channel not in ("release", "beta"):
        raise ReleaseError("channel must be release or beta")
    if not isinstance(merge_commit, str) or not SHA.fullmatch(merge_commit):
        raise ReleaseError("a full merge commit is required to resolve the release target")
    tag = "v" + version
    if not ((channel == "beta" and BETA.fullmatch(tag)) or (channel == "release" and STABLE.fullmatch(tag))):
        raise ReleaseError("version and channel differ")
    raw = read(Path(plan_dir) / (version + ".json"))
    if raw is None:
        return {"version": version, "channel": channel, "commit": merge_commit, "bridge": "none"}
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise ReleaseError("release target descriptor must be a JSON object")
    if data.get("version") != version or data.get("channel") != channel:
        raise ReleaseError("release target descriptor does not match the release PR version and channel")
    target = data.get("commit")
    if not isinstance(target, str) or not SHA.fullmatch(target):
        raise ReleaseError("release target descriptor must name a full 40-character commit SHA")
    data["bridge"] = bridge_role(data, default="none")
    if "ci_run_id" in data:
        ci_run_id = data["ci_run_id"]
        if type(ci_run_id) is not int or ci_run_id < 1:
            raise ReleaseError("release target descriptor ci_run_id must be a positive integer")
    return data


def resolve_target_commit(plan_dir, version, channel, merge_commit, cwd=None, runner=subprocess.check_output):
    target = release_descriptor(version, channel, merge_commit, plan_dir)["commit"]
    if target != merge_commit:
        try:
            runner(["git", "merge-base", "--is-ancestor", target, merge_commit],
                   cwd=cwd, text=True, timeout=60)
        except subprocess.CalledProcessError as exc:
            raise ReleaseError("pinned release target commit is not an ancestor of the merge commit") from exc
    return target


def verify_artifacts(plan_path, repository, channel, commit, additional=(), merge_commit=""):
    plan = load_plan(plan_path, repository, channel, commit)
    expected_merge = merge_commit or commit
    if not isinstance(expected_merge, str) or not SHA.fullmatch(expected_merge) or plan.get("merge_commit") != expected_merge:
        raise ReleaseError("the verified release plan does not name the actual merge commit")
    artifacts = list(plan["artifacts"])
    by_name = {item["name"]: item for item in artifacts}
    for directory in additional:
        for path in sorted(Path(directory).iterdir()):
            if path.is_file():
                item = {"name": path.name, "path": str(path), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()}
                existing = by_name.get(path.name)
                if existing is not None:
                    # The same verified download may be presented again by another platform's job. A different path
                    # with the same bytes is fine; changed bytes or a different hash is never a duplicate to ignore.
                    if existing["sha256"] != item["sha256"]:
                        raise ReleaseError("another platform's artifact already owns this name: " + path.name)
                    continue
                by_name[path.name] = item
    artifacts = sorted(by_name.values(), key=lambda item: item["name"])
    if not artifacts:
        raise ReleaseError("the verified release plan has no artifacts")
    plan["artifacts"] = artifacts
    for item in plan["artifacts"]:
        path = Path(item.get("path", ""))
        if (not path.is_file() or path.is_symlink() or item.get("name") != path.name
                or hashlib.sha256(path.read_bytes()).hexdigest() != item.get("sha256")):
            raise ReleaseError("a verified artifact is missing, renamed or differs from its receipt")
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def find_release_pr(repository, tag, commit, gh="gh", runner=subprocess.run):
    """Return the unique merged administrator release PR number owning (tag, commit), or None."""
    validate_identity(repository, commit)
    if STABLE.fullmatch(tag):
        channel = "release"
    elif BETA.fullmatch(tag):
        channel = "beta"
    else:
        return None
    version = tag[1:]
    # Paginate release titles, then match the version exactly. Re-read each PR because
    # search results alone cannot establish the owner or the pinned target.
    query = urlencode({"q": f'repo:{repository} is:pr is:merged base:main author:chyroc release in:title',
                       "per_page": 100})
    res = runner([gh, "api", "--paginate", "--slurp", "search/issues?" + query],
                 capture_output=True, text=True, timeout=120, check=True)
    pages = json.loads(res.stdout)
    numbers = {item["number"] for page in pages for item in page["items"]
               if (match := TITLE_VERSION.fullmatch(item["title"])) and match[1] == version}
    if (not pages or any(page["incomplete_results"] for page in pages)
            or sum(len(page["items"]) for page in pages) != pages[0]["total_count"]):
        raise ReleaseError("incomplete release PR search")
    owners = set()
    for number in numbers:
        pr = json.loads(runner([gh, "api", f"repos/{repository}/pulls/{number}"],
                               capture_output=True, text=True, timeout=60, check=True).stdout)
        if not isinstance(pr, dict) or not pr.get("merged_at") or pr.get("draft") is not False:
            continue
        if (pr.get("base") or {}).get("ref") != "main":
            continue
        if ((pr.get("head") or {}).get("repo") or {}).get("full_name") != repository:
            continue
        if (pr.get("user") or {}).get("login") != "chyroc" or (pr.get("merged_by") or {}).get("login") != "chyroc":
            continue
        try:
            pr_version = release_title(pr.get("title", ""), channel == "beta")
        except ReleaseError:
            continue
        if pr_version != version:
            continue
        merge_sha = pr.get("merge_commit_sha") or ""
        if SHA.fullmatch(merge_sha):
            desc_res = runner(
                [gh, "api", f"repos/{repository}/contents/.github/release-prs/{version}.json?ref={merge_sha}"],
                capture_output=True, text=True, timeout=60,
            )
            if desc_res.returncode != 0:
                combined = (desc_res.stdout or "") + "\n" + (desc_res.stderr or "")
                if "404" in combined or "Not Found" in combined:
                    if merge_sha == commit:
                        owners.add(number)
                    continue
                raise ReleaseError("could not read pinned release PR descriptor")
            payload = json.loads(desc_res.stdout or "{}")
            raw_b64 = "".join(str(payload.get("content", "")).split())
            if not raw_b64:
                continue
            descriptor = json.loads(base64.b64decode(raw_b64).decode("utf-8"))
            if (isinstance(descriptor, dict) and descriptor.get("version") == version
                    and descriptor.get("channel") == channel and descriptor.get("commit") == commit):
                owners.add(number)
    if len(owners) > 1:
        raise ReleaseError("multiple release PRs own this tag and source")
    return next(iter(owners), None)


def _parse_sha256sums(text):
    digests = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        match = re.fullmatch(r"([0-9a-f]{64})  ([^\r\n/\\]+)", line)
        if match is None or match.group(2) in (".", "..") or match.group(2) in digests:
            raise ReleaseError("SHA256SUMS contains malformed or duplicate entries")
        digests[match.group(2)] = match.group(1)
    return digests


def rebind_signed_darwin(plan_path, directory, repository, channel, commit, merge_commit=""):
    """Audit and rebind only the 10 Darwin CLI archives, SHA256SUMS, and latest.json after Developer ID signing."""
    plan = load_plan(plan_path, repository, channel, commit)
    expected_merge = merge_commit or commit
    if not isinstance(expected_merge, str) or not SHA.fullmatch(expected_merge) or plan.get("merge_commit") != expected_merge:
        raise ReleaseError("the verified release plan does not name the actual merge commit")
    directory = Path(directory)
    if not directory.is_dir() or directory.is_symlink():
        raise ReleaseError("release downloads directory must be a real directory")
    prior = {item["name"]: item for item in plan["artifacts"]}
    if len(prior) != len(plan["artifacts"]) or not DARWIN_REBIND_ALLOWED.issubset(prior):
        raise ReleaseError("release plan artifacts are missing required Darwin CLI or index entries")

    entries = [path for path in sorted(directory.iterdir())]
    for path in entries:
        if path.is_symlink() or not path.is_file():
            raise ReleaseError("release downloads must contain only regular files: " + path.name)
    actual_names = {path.name for path in entries}
    if actual_names != set(prior):
        raise ReleaseError("signed release downloads differ from the verified plan file list")

    actual_digests = {}
    for path in entries:
        actual_digests[path.name] = hashlib.sha256(path.read_bytes()).hexdigest()
    for name, digest in actual_digests.items():
        if name not in DARWIN_REBIND_ALLOWED and digest != prior[name]["sha256"]:
            raise ReleaseError("non-darwin artifact changed during Darwin signing: " + name)
    for name in sorted(DARWIN_CLI_ARCHIVES):
        if actual_digests[name] == prior[name]["sha256"]:
            raise ReleaseError("Darwin CLI archive digest was not updated after signing: " + name)

    manifest = json.loads((directory / "latest.json").read_text(encoding="utf-8"))
    if (manifest.get("version") != plan.get("version") or manifest.get("commit") != plan.get("commit")
            or manifest.get("build") != plan.get("build") or manifest.get("channel", "release") != plan.get("channel")):
        raise ReleaseError("the signed manifest is not the release PR's exact version, source, build and channel")
    verify_manifest_supersedes(manifest, plan.get("supersedes"))

    if manifest.get("notes", "") != plan.get("notes", ""):
        raise ReleaseError("Darwin signing changed the verified release notes")
    listed_names = set()
    for group in ("files", "links"):
        for item in manifest.get(group, {}).values():
            name = item.get("name")
            if name not in actual_names:
                raise ReleaseError("the signed manifest names a download absent from the verified artifacts")
            check_manifest_bytes(directory, item)
            listed_names.add(name)
    for group in ("programs", "nodes", "helpers"):
        for platforms in manifest.get(group, {}).values():
            for item in platforms.values():
                name = item.get("name")
                if name not in actual_names:
                    raise ReleaseError("the signed manifest names a node/helper absent from the verified artifacts")
                check_manifest_bytes(directory, item)
                listed_names.add(name)
    if not DARWIN_CLI_ARCHIVES.issubset(listed_names):
        raise ReleaseError("the signed manifest does not list all 10 Darwin CLI archives")

    sums = _parse_sha256sums((directory / "SHA256SUMS").read_text(encoding="utf-8"))
    check_deployed_commits(directory, plan["commit"], manifest, sums)
    expected_checksummed = {name for name in actual_names if name.endswith(".gz") or name == DEPLOYED_COMMITS_NAME}
    if set(sums) != expected_checksummed:
        raise ReleaseError("SHA256SUMS entries do not match the release archives and deployed-commits.txt")
    for name, expected_sum in sums.items():
        if actual_digests.get(name) != expected_sum:
            raise ReleaseError("SHA256SUMS digest mismatch for " + name)

    updated_artifacts = []
    for item in plan["artifacts"]:
        name = item["name"]
        if name in DARWIN_REBIND_ALLOWED:
            updated_artifacts.append({**item, "sha256": actual_digests[name]})
        else:
            updated_artifacts.append(item)
    plan["artifacts"] = updated_artifacts
    plan["darwin_cli_signed"] = True
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--channel", choices=("release", "beta"), default="")
    sub = parser.add_subparsers(dest="command", required=True)
    for command in ("tag", "finalize-body"):
        action = sub.add_parser(command)
        action.add_argument("--plan", type=Path, required=True)
    verify = sub.add_parser("verify-pr")
    verify.add_argument("--pr-json", type=Path, required=True)
    verify.add_argument("--merged", action="store_true")
    verify.add_argument("--commit", default="")
    version = sub.add_parser("next-version")
    version.add_argument("--version", default="")
    version.add_argument("--stable-tag", default="")
    version.add_argument("--reserved", nargs="*", default=[])
    schedule = sub.add_parser("schedule-version")
    schedule.add_argument("--bridge", choices=("auto", "none", "self", "required"), default="auto")
    schedule.add_argument("--stable-tag", required=True)
    schedule.add_argument("--commit", required=True)
    schedule.add_argument("--previous-commit", required=True)
    schedule.add_argument("--subjects", type=Path, required=True)
    schedule.add_argument("--reserved", nargs="*", default=[])
    plan = sub.add_parser("plan")
    plan.add_argument("--version", required=True)
    plan.add_argument("--commit", required=True)
    plan.add_argument("--pr", type=int, required=True)
    plan.add_argument("--merge-commit", required=True)
    plan.add_argument("--build", type=int, required=True)
    plan.add_argument("--source-commit", required=True)
    plan.add_argument("--out", type=Path, required=True)
    dispatch = sub.add_parser("dispatch-plan")
    dispatch.add_argument("--version", required=True)
    dispatch.add_argument("--commit", required=True)
    dispatch.add_argument("--build", type=int, required=True)
    dispatch.add_argument("--root", type=Path, default=Path("."))
    dispatch.add_argument("--bridge", choices=("auto", "none", "self", "required"), default="auto")
    dispatch.add_argument("--supersedes", action="append", default=[])
    dispatch.add_argument("--out", type=Path, required=True)
    dispatch.add_argument("--gh", default="gh")
    resolve_sup = sub.add_parser("resolve-supersedes")
    resolve_sup.add_argument("--version", required=True)
    resolve_sup.add_argument("--commit", required=True)
    resolve_sup.add_argument("--supersedes", action="append", default=[])
    resolve_sup.add_argument("--lookback", type=int, default=DEFAULT_SUPERSEDES_LOOKBACK)
    resolve_sup.add_argument("--out", type=Path)
    resolve_sup.add_argument("--gh", default="gh")
    check_sup = sub.add_parser("check-supersedes")
    check_sup.add_argument("--plan", type=Path)
    check_sup.add_argument("--descriptor", type=Path)
    check_sup.add_argument("--version", default="")
    check_sup.add_argument("--commit", default="")
    check_sup.add_argument("--manifest", type=Path)
    check_sup.add_argument("--lookback", type=int, default=DEFAULT_SUPERSEDES_LOOKBACK)
    check_sup.add_argument("--gh", default="gh")
    check = sub.add_parser("check-plan")
    check.add_argument("--plan", type=Path, required=True)
    check.add_argument("--commit", required=True)
    build_parser = sub.add_parser("next-build")
    build_parser.add_argument("--current", type=int, required=True)
    bind = sub.add_parser("bind-cli-web")
    bind.add_argument("--plan", type=Path, required=True)
    bind.add_argument("--downloads", type=Path, required=True)
    verify_artifacts_parser = sub.add_parser("verify-artifacts")
    verify_artifacts_parser.add_argument("--plan", type=Path, required=True)
    verify_artifacts_parser.add_argument("--commit", required=True)
    verify_artifacts_parser.add_argument("--plan-sha256")
    verify_artifacts_parser.add_argument("--merge-commit", default="")
    verify_artifacts_parser.add_argument("--add", type=Path, nargs="*", default=[])
    resolve = sub.add_parser("resolve-target")
    resolve.add_argument("--dir", type=Path, required=True)
    resolve.add_argument("--version", required=True)
    resolve.add_argument("--merge-commit", required=True)
    merged = sub.add_parser("verify-merged-pr")
    merged.add_argument("--pr-json", type=Path, required=True)
    merged.add_argument("--commit", required=True)
    merged.add_argument("--actor", required=True)
    find_pr = sub.add_parser("find-release-pr")
    find_pr.add_argument("--tag", required=True)
    find_pr.add_argument("--commit", required=True)
    find_pr.add_argument("--gh", default="gh")
    rebind = sub.add_parser("rebind-signed-darwin")
    rebind.add_argument("--plan", type=Path, required=True)
    rebind.add_argument("--downloads", type=Path, required=True)
    rebind.add_argument("--commit", required=True)
    rebind.add_argument("--merge-commit", default="")
    args = parser.parse_args(argv)
    if not REPOSITORY.fullmatch(args.repository):
        raise ReleaseError("repository must be owner/name")
    if args.command != "dispatch-plan" and not args.channel:
        parser.error("--channel is required for " + args.command)
    if args.command == "dispatch-plan":
        data = dispatch_plan(args.out, args.repository, args.version, args.commit, args.build,
                             args.root, bridge=args.bridge, gh=args.gh,
                             supersedes=args.supersedes, enforce_supersedes=True)
        print(data["tag"])
        return 0
    if args.command == "resolve-supersedes":
        explicit = _parse_supersedes_args(args.supersedes)
        if args.channel == "beta":
            if explicit:
                raise ReleaseError("supersedes is only valid for stable releases")
            resolved = []
        else:
            validate_supersedes(explicit, "release", args.version, commit=args.commit)
            required = _resolve_required_supersedes_for_repo(
                args.repository, args.version, args.commit,
                explicit_supersedes=explicit, lookback=args.lookback, gh=args.gh,
            )
            resolved = merge_supersedes(required, explicit, version=args.version, commit=args.commit)
        rendered = json.dumps(resolved, indent=2) + "\n"
        if args.out is not None:
            args.out.parent.mkdir(parents=True, exist_ok=True)
            args.out.write_text(rendered, encoding="utf-8")
        else:
            print(rendered, end="")
        return 0
    if args.command == "check-supersedes":
        if args.plan is not None:
            source = json.loads(args.plan.read_text(encoding="utf-8"))
            if not isinstance(source, dict):
                raise ReleaseError("release plan must be a JSON object")
            version, commit = source.get("version", ""), source.get("commit", "")
            declared = source.get("supersedes")
            context = f"release plan for v{version}"
        elif args.descriptor is not None:
            source = json.loads(args.descriptor.read_text(encoding="utf-8"))
            if not isinstance(source, dict):
                raise ReleaseError("release descriptor must be a JSON object")
            version, commit = source.get("version", ""), source.get("commit", "")
            declared = source.get("supersedes")
            context = f"release descriptor for v{version}"
        else:
            version, commit, declared = args.version, args.commit, []
            context = f"stable release v{version}"
        if args.channel == "beta":
            if declared:
                raise ReleaseError("supersedes is only valid for stable releases")
            return 0
        validated = validate_supersedes(declared, "release", version, commit=commit)
        required = _resolve_required_supersedes_for_repo(
            args.repository, version, commit,
            explicit_supersedes=validated, lookback=args.lookback, gh=args.gh,
        )
        verify_required_supersedes(validated, required, version=version, channel="release",
                                   commit=commit, context=context)
        if args.manifest is not None:
            manifest = json.loads(args.manifest.read_text(encoding="utf-8"))
            verify_manifest_supersedes(manifest, required)
            verify_manifest_supersedes(manifest, validated)
        print(f"Verified supersedes for v{version} ({len(required)} required, {len(validated)} declared)")
        return 0
    if args.command in ("tag", "finalize-body"):
        data = json.loads(args.plan.read_text(encoding="utf-8"))
        if data["repository"] != args.repository or data["channel"] != args.channel:
            raise ReleaseError("unexpected release repository or channel")
        if args.command == "tag":
            ensure_tag(data)
        else:
            finalize_body(data, args.plan.parent)
    elif args.command == "verify-pr":
        print(verify_pr(json.loads(args.pr_json.read_text(encoding="utf-8")), args.repository, args.channel == "beta", args.merged, args.commit))
    elif args.command == "next-version":
        print(next_version(args.repository, args.channel == "beta", args.version, stable_tag=args.stable_tag, reserved=args.reserved))
    elif args.command == "schedule-version":
        subjects = args.subjects.read_text(encoding="utf-8").splitlines()
        policy = json.loads(Path(POLICY_PATH).read_text(encoding="utf-8"))
        bridge = scheduled_bridge(policy) if args.bridge == "auto" else args.bridge
        selected = schedule_version(args.repository, args.channel, args.stable_tag, args.commit, args.previous_commit,
                                    subjects, args.reserved, bridge=bridge, recommended_bridge=policy["recommended_bridge"])
        if selected:
            print(selected, bridge)
        else:
            print('No new release needed; the exact source is already published.')
    elif args.command == "next-build":
        print(next_build(args.current))
    elif args.command == "plan":
        if args.pr < 1:
            raise ReleaseError("release PR number must be positive")
        validate_identity(args.repository, args.merge_commit)
        descriptor = release_descriptor(args.version, args.channel, args.merge_commit)
        if descriptor["commit"] != args.commit:
            raise ReleaseError("descriptor differs from resolved release identity")
        if args.channel == "release":
            declared = validate_supersedes(descriptor.get("supersedes"), "release", args.version, commit=args.commit)
            required = _resolve_required_supersedes_for_repo(
                args.repository, args.version, args.commit, explicit_supersedes=declared,
            )
            verify_required_supersedes(declared, required, version=args.version, channel="release",
                                       commit=args.commit, context=f"release PR descriptor for v{args.version}")
        data = publication_plan(args.out, args.repository, descriptor, args.build, args.pr,
                                args.merge_commit, args.source_commit)
        print(data["tag"])
    elif args.command == "verify-merged-pr":
        print(verify_merged_pr(json.loads(args.pr_json.read_text(encoding="utf-8")), args.repository, args.channel, args.commit, args.actor))
    elif args.command == "find-release-pr":
        found = find_release_pr(args.repository, args.tag, args.commit, gh=args.gh)
        if found is not None:
            print(found)
    elif args.command == "rebind-signed-darwin":
        data = rebind_signed_darwin(args.plan, args.downloads, args.repository, args.channel, args.commit, args.merge_commit)
        print("Rebound signed Darwin CLI artifacts for %s" % data["tag"])
    elif args.command == "bind-cli-web":
        data = bind_cli_web(args.plan, args.downloads)
        print('Bound %d verified CLI/Web artifacts' % len(data['artifacts']))
    elif args.command == "verify-artifacts":
        if args.plan_sha256 is not None:
            verify_plan_digest(args.plan, args.plan_sha256)
        data = verify_artifacts(args.plan, args.repository, args.channel, args.commit, args.add, args.merge_commit)
        print('Verified %d artifacts for %s' % (len(data['artifacts']), data['tag']))
    elif args.command == "resolve-target":
        print(resolve_target_commit(args.dir, args.version, args.channel, args.merge_commit))
    else:
        data = load_plan(args.plan, args.repository, args.channel, args.commit)
        print(json.dumps({key: data[key] for key in ("tag", "version", "build", "commit", "pr")}, sort_keys=True))


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ReleaseError, OSError, ValueError, subprocess.SubprocessError) as error:
        print("Release coordination failed: " + str(error), file=sys.stderr)
        sys.exit(1)
