#!/usr/bin/env python3
"""Run Go guard suites once. Only failing tests need a comparison with the merge base."""
import argparse
from collections import Counter, defaultdict
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time


SERVER_MODULE_PREFIX = "github.com/nwverse/persona/server/"
PANIC_SENTINEL = "__archguard_delta_panic__\n"
PANIC_FOLLOW_UP_ROUNDS = 3
GOROUTINE_PANIC_RE = re.compile(r"panic:\s+(?:Fail|Log|Skip)\s+in goroutine after\s+(\S+)\s+has completed")


@dataclass(frozen=True)
class Target:
    name: str
    packages: tuple
    run: str = ""
    tags: tuple = ()
    goflags: tuple = ()
    include_continuations: bool = False


ARCHGUARD_TARGET = Target(
    name="archguard",
    packages=("./internal/archguard/...",),
)

CROSS_CUTTING_TARGETS = (
    Target(
        name="whole-guards",
        packages=(
            "./internal/i18n",
            "./internal/lazyre",
            "./internal/tzguard",
            "./internal/hub/storeguard",
            "./plugins",
            "./internal/prompts",
            "./internal/mcptoolgolden",
            "./internal/extension/conformance",
            "./internal/assistant/tooltelemetry",
        ),
        include_continuations=True,
    ),
    Target(
        name="depguard",
        packages=(
            "./cmd/persona-hub",
            "./cmd/persona-manager",
            "./cmd/persona-node",
            "./cmd/personad",
            "./internal/update",
            "./internal/upgrade",
            "./internal/hubcli",
        ),
        run=(
            "^(TestPersonaHubDoesNotLinkTheManager"
            "|TestPersonaManagerDoesNotLinkTheHub"
            "|TestPersonaManagerDoesNotLinkTheNodeAgentExecRoot"
            "|TestPersonaNodeDoesNotLinkTheHubOrTheManager"
            "|TestPersonadDoesNotLinkTelegram"
            "|TestOneBuild"
            "|TestPublishedHubPolicy"
            "|TestBridgePolicy.*"
            "|TestPreflightExportsCompiledDeclaration)$"
        ),
        include_continuations=True,
    ),
    Target(
        name="lark-inventory",
        packages=("./internal/modules/lark",),
        run="^TestLarkMigrationInventory$",
        include_continuations=True,
    ),
    Target(
        name="hub-guards",
        packages=("./internal/hub",),
        run=(
            "^(TestHubAnswersOnlyItsOwnRoutes"
            "|TestHubDoesNotImportTheManager"
            "|TestHubCallsNoModel"
            "|TestHubStoreStaysSmall"
            "|TestTheHubOpensNoneOfTheManagersFiles"
            "|TestGoldenMCPTools"
            "|TestNoWholeListMCPToolGoldens"
            "|TestRouteScopes"
            "|TestEveryExtensionRouteIsBounded)$"
        ),
        goflags=(
            "-gcflags=github.com/nwverse/persona/server/internal/hub=-dwarf=false",
            "-ldflags=-w",
        ),
        include_continuations=True,
    ),
    Target(
        name="assistant-prompt-guards",
        packages=("./internal/assistant",),
        tags=(
            "assistant_shard",
            "assistant_tools_prompts",
            "assistant_supervise",
            "assistant_approvals_asks",
        ),
        run=(
            "^(TestPromptSizeRatchet"
            "|TestSupervisionPolicySizeBudget"
            "|TestOutboundPromptsFitExistingBudget"
            "|TestGoldenSupervisionInstructions"
            "|TestGoldenMCPDiscoveryLanguages"
            "|TestGoldenAssistantClaudeMD"
            "|TestGoldenAssistantClaudeMDLanguage"
            "|TestGoldenMainHandoff"
            "|TestGoldenAssistantViewRepair"
            "|TestGoldenAssistantVisualReplies)$"
        ),
        goflags=(
            "-gcflags=github.com/nwverse/persona/server/internal/assistant=-dwarf=false",
            "-ldflags=-w",
        ),
        include_continuations=True,
    ),
)

SUITES = {
    "archguard": (ARCHGUARD_TARGET,),
    "cross-cutting": CROSS_CUTTING_TARGETS,
}


def _module_path(root):
    go_mod = Path(root) / "server/go.mod"
    if go_mod.is_file():
        match = re.search(r"^module\s+(\S+)", go_mod.read_text(encoding="utf-8"), re.M)
        if match:
            return match.group(1)
    return SERVER_MODULE_PREFIX[:-1]


def _relative_package(pkg, module_path=None):
    mod = module_path or SERVER_MODULE_PREFIX[:-1]
    if pkg == mod:
        return "."
    prefix = mod + "/"
    if pkg.startswith(prefix):
        return "./" + pkg[len(prefix):]
    return pkg


def _target_packages(root, target, only, module_path=None):
    if not only:
        return list(target.packages)
    # Narrow the base rerun to only the packages that actually failed on HEAD when they map cleanly to directories.
    server_dir = Path(root) / "server"
    narrowed = []
    for pkg in sorted({pkg for pkg, _ in only}):
        rel = _relative_package(pkg, module_path)
        if not rel.startswith("./") and rel != ".":
            return list(target.packages)
        pkg_dir = server_dir if rel == "." else server_dir / rel[2:]
        if pkg_dir.is_dir():
            narrowed.append(rel)
    return narrowed


def _exact_run_pattern(only):
    # Go splits -run at unescaped slashes. Match each subtest component exactly.
    names = sorted({name for _, name in only})
    return "|".join("/".join("^" + re.escape(part) + "$" for part in name.split("/"))
                    for name in names)


def _run_alternatives(pattern):
    grouped = re.fullmatch(r"\^\((.+)\)\$", pattern)
    if grouped:
        return grouped.group(1).split("|"), True
    single = re.fullmatch(r"\^(.+)\$", pattern)
    if single:
        return [single.group(1)], True
    return pattern.split("|"), False


def _go_test_cmd(target, packages, *, parallel=0, run_pattern=""):
    cmd = ["go", "test", "-json", "-count=1", "-trimpath"]
    if parallel > 0:
        cmd += ["-p", str(parallel)]
    if target.tags:
        cmd += ["-tags", ",".join(target.tags)]
    if target.goflags:
        cmd += list(target.goflags)
    cmd += list(packages)
    if run_pattern:
        cmd += ["-run", run_pattern]
    return cmd


def _new_parse_state():
    return {
        "output": defaultdict(list),
        "errors": defaultdict(Counter),
        "failed_tests": set(),
        "packages_failed": set(),
        "build_failed_pkgs": set(),
        "ran_top_tests": defaultdict(set),
        "panicked_tests": set(),
        "panicked_packages": set(),
    }


def _parse_json_events(stdout, target, root_prefix, state):
    accepted_types = ("error", "error-continue") if target.include_continuations else ("error",)
    run_started = defaultdict(set)
    run_finished = defaultdict(set)
    run_pkg_failed = set()
    run_pkg_panic = set()
    run_test_panic = set()
    run_late_panic = defaultdict(set)

    for line in stdout.splitlines():
        if not line.startswith("{"):
            continue
        event = json.loads(line)
        action = event.get("Action")
        pkg, test = event.get("Package"), event.get("Test")
        if action == "build-fail" or event.get("FailedBuild"):
            state["build_failed_pkgs"].add(pkg or event.get("ImportPath") or "<build>")
        if "Output" in event:
            text = event["Output"]
            state["output"][pkg, test].append(text)
            for raw_line in text.splitlines():
                if raw_line.lstrip().startswith("panic:"):
                    if pkg:
                        run_pkg_panic.add(pkg)
                    if pkg and test:
                        run_test_panic.add((pkg, test))
                    match = GOROUTINE_PANIC_RE.search(raw_line)
                    if match and pkg:
                        run_late_panic[pkg].add(match.group(1))
        # Go 1.27 identifies the first line of each error separately from logs,
        # continuations (fix and rerun advice) and timing information.
        # Non-archguard guards such as TestHardcodedChineseBaseline and TestDefaultIdentityPromptsUnchanged
        # emit a static first line and put each offending file or hash on error-continue lines, so targets
        # with include_continuations=True keep both types.
        if event.get("OutputType") in accepted_types:
            message = re.sub(r"^\s*.*?_test\.go:\d+: ", "", event["Output"]).replace(root_prefix, "")
            state["errors"][pkg, test][message] += 1
        if action == "run" and test:
            run_started[pkg].add(test)
            if "/" not in test:
                state["ran_top_tests"][pkg].add(test)
        elif action in ("pass", "fail", "skip") and test:
            run_finished[pkg].add(test)
            if "/" not in test:
                state["ran_top_tests"][pkg].add(test)
        if action == "fail":
            if test:
                state["failed_tests"].add((pkg, test))
            elif pkg:
                run_pkg_failed.add(pkg)
                state["packages_failed"].add(pkg)

    for pkg in run_pkg_failed - state["build_failed_pkgs"]:
        unfinished = run_started[pkg] - run_finished[pkg]
        if pkg in run_pkg_panic or unfinished or run_late_panic[pkg]:
            state["panicked_packages"].add(pkg)
            for name in unfinished:
                state["failed_tests"].add((pkg, name))
                state["panicked_tests"].add((pkg, name))
            for name in run_late_panic[pkg]:
                state["failed_tests"].add((pkg, name))
                state["panicked_tests"].add((pkg, name))
            for p_pkg, p_test in run_test_panic:
                if p_pkg == pkg:
                    state["failed_tests"].add((p_pkg, p_test))
                    state["panicked_tests"].add((p_pkg, p_test))


def _list_package_tests(root, target, pkg_arg, base):
    cmd = ["go", "test", "-list", target.run or "."]
    if target.tags:
        cmd += ["-tags", ",".join(target.tags)]
    cmd.append(pkg_arg)
    result = subprocess.run(cmd, cwd=Path(root) / "server", env=dict(os.environ, CI_BASE_SHA=base),
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if result.returncode != 0:
        raise RuntimeError(f"{target.name}: go test -list failed for {pkg_arg}: {result.stderr.strip()}")
    return [line.strip() for line in result.stdout.splitlines() if re.fullmatch(r"Test\S*", line.strip())]


def _verify_ran_tests(target, packages, module_path, ran_top_tests):
    all_ran = {name for names in ran_top_tests.values() for name in names}
    if target.run:
        alternatives, anchored = _run_alternatives(target.run)
        matcher = re.fullmatch if anchored else re.search
        missing = [alt for alt in alternatives if not any(matcher(alt, name) for name in all_ran)]
        if missing:
            raise RuntimeError(
                f"{target.name}: -run filter matched no top-level test(s) on HEAD: {', '.join(missing)}"
            )
        return

    missing_pkgs = []
    for rel in packages:
        if rel.endswith("/...") or rel == "...":
            continue
        expected = module_path if rel == "." else (f"{module_path}/{rel[2:]}" if rel.startswith("./") else rel)
        if not ran_top_tests.get(expected):
            missing_pkgs.append(rel)
    if missing_pkgs:
        raise RuntimeError(
            f"{target.name}: package(s) ran no top-level tests on HEAD: {', '.join(missing_pkgs)}"
        )
    if not all_ran:
        raise RuntimeError(f"{target.name}: ran no top-level tests on HEAD")


def failures(root, base, only=(), *, target=None, parallel=0):
    target = target or ARCHGUARD_TARGET
    mod_path = _module_path(root)
    packages = _target_packages(root, target, only, mod_path)
    if only and not packages:
        # None of the packages that failed on HEAD exist on the merge base, so every failure is new.
        return {}

    run_pattern = _exact_run_pattern(only) if only else target.run
    cmd = _go_test_cmd(target, packages, parallel=parallel, run_pattern=run_pattern)
    result = subprocess.run(cmd, cwd=Path(root) / "server", env=dict(os.environ, CI_BASE_SHA=base),
                            stdout=subprocess.PIPE, text=True)
    if only and not result.returncode:
        return {}

    state = _new_parse_state()
    root_prefix = str(root) + "/"
    _parse_json_events(result.stdout, target, root_prefix, state)
    any_nonzero = bool(result.returncode)

    if not only:
        if state["build_failed_pkgs"]:
            for lines in state["output"].values():
                print("".join(lines), end="", file=sys.stderr)
            raise RuntimeError(f"{target.name} did not report a complete set of named test failures")

        # After a panic on HEAD, run any remaining top-level tests in the panicked package in fresh processes
        # so a pre-existing or new panic cannot hide failures in tests that were never reached.
        for pkg in sorted(state["panicked_packages"]):
            if not state["ran_top_tests"][pkg]:
                for lines in state["output"].values():
                    print("".join(lines), end="", file=sys.stderr)
                raise RuntimeError(f"{target.name}: {pkg} panicked before running any top-level test")
            pkg_arg = _relative_package(pkg, mod_path)
            listed = _list_package_tests(root, target, pkg_arg, base)
            if not listed:
                raise RuntimeError(f"{target.name}: go test -list returned no tests for panicked package {pkg}")
            remaining = [name for name in listed if name not in state["ran_top_tests"][pkg]]
            for _ in range(PANIC_FOLLOW_UP_ROUNDS):
                if not remaining:
                    break
                before_ran = set(state["ran_top_tests"][pkg])
                follow_run = "^(" + "|".join(re.escape(name) for name in remaining) + ")$"
                follow_cmd = _go_test_cmd(target, (pkg_arg,), parallel=parallel, run_pattern=follow_run)
                follow = subprocess.run(follow_cmd, cwd=Path(root) / "server",
                                        env=dict(os.environ, CI_BASE_SHA=base),
                                        stdout=subprocess.PIPE, text=True)
                any_nonzero = any_nonzero or bool(follow.returncode)
                _parse_json_events(follow.stdout, target, root_prefix, state)
                if state["build_failed_pkgs"]:
                    for lines in state["output"].values():
                        print("".join(lines), end="", file=sys.stderr)
                    raise RuntimeError(f"{target.name}: build failure during panic follow-up for {pkg}")
                remaining = [name for name in listed if name not in state["ran_top_tests"][pkg]]
                if state["ran_top_tests"][pkg] == before_ran:
                    break
            if remaining:
                for lines in state["output"].values():
                    print("".join(lines), end="", file=sys.stderr)
                raise RuntimeError(
                    f"{target.name}: {pkg} left {len(remaining)} test(s) unrun after panic follow-ups: "
                    f"{', '.join(remaining[:5])}"
                )

        if not any_nonzero:
            _verify_ran_tests(target, packages, mod_path, state["ran_top_tests"])
            return {}

    for key in state["panicked_tests"]:
        state["errors"][key][PANIC_SENTINEL] += 1

    if (
        state["build_failed_pkgs"]
        or not state["failed_tests"]
        or state["packages_failed"] != {pkg for pkg, _ in state["failed_tests"]}
    ):
        # A build error or an interrupted test run cannot prove a pre-existing failure.
        for lines in state["output"].values():
            print("".join(lines), end="", file=sys.stderr)
        raise RuntimeError(f"{target.name} did not report a complete set of named test failures")

    if not only:
        _verify_ran_tests(target, packages, mod_path, state["ran_top_tests"])

    parents = {(pkg, name.rsplit("/", 1)[0]) for pkg, name in state["failed_tests"] if "/" in name}
    return {
        key: (state["errors"][key], "".join(state["output"][key]))
        for key in state["failed_tests"]
        if key not in parents or state["errors"][key]
    }


def over_limit(test, message):
    """Match whole count diagnostics. Named additions and baseline edits stay literal."""
    # guardDiagnostic in server/internal/archguard/archguard_test.go cuts at ". FIX " and ". WHY ".
    # Go 1.27 marks only the resulting "Violated: ..." line as OutputType == "error".
    if test == "TestAssistantRootOnlyShrinks":
        match = re.fullmatch(
            r"Violated: RULE assistant-root-((?:test-)?files|fields|(?:src|test)-lines) internal/assistant "
            r"has ([0-9]+) ((?:source|test) (?:files|lines)|Service fields), above its limit ([0-9]+): "
            r"baseline [0-9]+ \+ [0-9]+ allowances in the tree; ([0-9]+) at the merge base\n?", message)
        if match:
            rule, actual, unit, limit, base = match.groups()
            metric = rule, unit, base
    elif test in ("TestRootPackageSizeOnlyShrinks/hub", "TestRootPackageSizeOnlyShrinks/node"):
        pkg = test.split("/")[1]
        match = re.fullmatch(
            rf"Violated: RULE {pkg}-root internal/{pkg} ((?:src|test)_(?:files|lines)) "
            r"is ([0-9]+), above its limit ([0-9]+)\n?", message)
        if match:
            metric, actual, limit = match.groups()
    elif test == "TestAssistantHostWidthOnlyShrinks":
        match = re.fullmatch(
            r"Violated: RULE assistant-host-width internal/assistant/([\w/]+'s Host|platform\.\w+) "
            r"declares ([0-9]+) methods, above the ([0-9]+) it may \(baseline [0-9]+; "
            r"([0-9]+) at the merge base\)\n?", message)
        if match:
            subject, actual, limit, base = match.groups()
            metric = subject, base
    elif test == "TestPromptSizeRatchet":
        match = re.fullmatch(
            r"(\S+) grew from ([0-9]+) to ([0-9]+) bytes; .*\n?", message)
        if match:
            piece, limit, actual = match.groups()
            metric = ("prompt_size", piece)
    else:
        return None
    if match and int(actual) > int(limit):
        return metric, int(actual), int(limit)


def inherited(test, before, head):
    # A test ending in a panic on HEAD is never inherited from the base.
    if PANIC_SENTINEL in head:
        return False
    added = head - before
    if not added:
        return True
    available = defaultdict(list)
    for message in (before - head).elements():
        old = over_limit(test, message)
        if old:
            metric, actual, limit = old
            available[metric].append((limit, actual))
    # Match largest counts first, spending the smallest compatible limit only once.
    needed = [over_limit(test, message) for message in added.elements()]
    if None in needed:
        return False
    for metric, actual, limit in sorted(needed, reverse=True):
        match = min((pair for pair in available[metric] if pair[0] >= limit and pair[1] >= actual), default=None)
        if match is None:
            return False
        available[metric].remove(match)
    return True


def _run_target_failures(root, base, target, only=(), parallel=0):
    if target == ARCHGUARD_TARGET and parallel == 0:
        # Preserve the two/three-positional-argument call signature for callers and unit tests patching failures().
        return failures(root, base, only) if only else failures(root, base)
    return failures(root, base, only, target=target, parallel=parallel)


def check(root, base, *, suite="archguard", targets=None, parallel=0):
    selected = tuple(targets) if targets is not None else SUITES[suite]
    head_by_target = []
    for target in selected:
        started = time.monotonic()
        head = _run_target_failures(root, base, target, parallel=parallel)
        elapsed = time.monotonic() - started
        if head:
            head_by_target.append((target, head))
            if suite != "archguard" or len(selected) > 1:
                print(f"[{suite}] {target.name}: {len(head)} failing test(s) on HEAD ({elapsed:.1f}s); comparing with base")
        elif suite != "archguard" or len(selected) > 1:
            print(f"[{suite}] {target.name}: passed on HEAD ({elapsed:.1f}s)")

    if not head_by_target:
        if suite == "archguard" and targets is None:
            print("archguard passed on HEAD")
        else:
            print(f"{suite} passed on HEAD")
        return 0

    base_targets = [
        (target, {k: v for k, v in head.items() if PANIC_SENTINEL not in v[0]})
        for target, head in head_by_target
    ]
    before_by_target = {target.name: {} for target, _ in head_by_target}
    if any(only for _, only in base_targets):
        with tempfile.TemporaryDirectory(prefix=f"{suite}-") as temp:
            tree = Path(temp) / "base"
            git = ["git", "-C", str(root), "-c", "core.hooksPath=" + os.devnull, "worktree"]
            subprocess.run([*git, "add", "--quiet", "--detach", str(tree), base], check=True)
            try:
                for target, only in base_targets:
                    if only:
                        before_by_target[target.name] = _run_target_failures(tree, base, target, only, parallel=parallel)
            finally:
                subprocess.run([*git, "remove", "--force", str(tree)], check=True)

    new = False
    for target, head in head_by_target:
        before = before_by_target[target.name]
        for key, (errors, log) in sorted(head.items()):
            name = " ".join(key)
            if key in before and inherited(key[1], before[key][0], errors):
                print(f"::warning::{name} already fails on the base")
            else:
                print(f"::error::{name} adds a failure on HEAD")
                new = True
            print(log, end="")
    return int(new)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True)
    parser.add_argument("--suite", choices=tuple(SUITES), default="archguard")
    parser.add_argument("--parallel", type=int, default=0,
                        help="optional go test -p value (0 leaves Go's default)")
    args = parser.parse_args()
    try:
        sys.exit(check(Path.cwd(), args.base, suite=args.suite, parallel=args.parallel))
    except (OSError, RuntimeError, subprocess.CalledProcessError, ValueError) as error:
        sys.exit(f"::error::Cannot compare {args.suite} results: {error}")
