#!/usr/bin/env python3
"""Map literal Gradle project includes to forty balanced CI lanes with disjoint, exhaustive lint and unit tests."""
import argparse
from pathlib import Path
import re
import sys

# Each lane is one Gradle invocation, so the upstream tasks its parts share run once per lane. The parts are
# balanced by measured task time across forty lanes to keep the critical path <=3m30s even on
# partial/cold PR cache misses: nine disjoint Android lint lanes (splitting heavy `:feature:chat`, `:feature:settings`,
# `:feature:agents`, `:feature:assistant`, `:app`, and `:spacepro` into dedicated pods while `:platform:*` and fallback
# modules run in `lint-platform`), split
# APK assembly (`build-apk`) and Python/build-logic guard checks (`build-guards`), twenty-three disjoint unit-test lanes
# splitting `:feature:chat` into four strictly complementary shards (`ShotsA`, `ShotsB`, `CoreA`, and `CoreB`),
# splitting `:app` debug and release into three strictly complementary shards (`Shots`, `CoreA`, and `CoreB`),
# splitting `:feature:settings` into four strictly complementary shards (`ShotsA`, `ShotsB`, `CoreA`, and `CoreB`),
# splitting `:feature:assistant` into three strictly complementary shards (`ShotsA`, `ShotsB`, and `Core`),
# isolating `:feature:agents`, `:core:hub`, the remaining `:core:*` modules, and `:module:*`, split empty-module-list
# test (Shots/CoreA/CoreB) and lint lanes, and two parallel disposable real-hub client lanes (core-only and full).
PARTS = {
    "lint-core-module": ("lint-core", "lint-module"),
    "lint-feature-chat": ("lint-feature-chat",),
    "lint-feature-settings": ("lint-feature-settings",),
    "lint-feature-agents": ("lint-feature-agents",),
    "lint-feature-assistant": ("lint-feature-assistant",),
    "lint-feature-other": ("lint-feature-other",),
    "lint-app": ("lint-app",),
    "lint-platform": ("lint-platform",),
    "lint-spacepro": ("lint-spacepro",),
    "build-apk": ("build",),
    "build-guards": (),
    "test-feature-chat-shots-1": ("feature-chat-shots-1",),
    "test-feature-chat-shots-2": ("feature-chat-shots-2",),
    "test-feature-chat-core-1": ("feature-chat-core-1",),
    "test-feature-chat-core-2": ("feature-chat-core-2",),
    "test-feature-settings-shots-1": ("feature-settings-shots-1",),
    "test-feature-settings-shots-2": ("feature-settings-shots-2",),
    "test-feature-settings-core-1": ("feature-settings-core-1",),
    "test-feature-settings-core-2": ("feature-settings-core-2",),
    "test-feature-assistant-shots-1": ("feature-assistant-shots-1",),
    "test-feature-assistant-shots-2": ("feature-assistant-shots-2",),
    "test-feature-assistant-core": ("feature-assistant-core",),
    "test-feature-agents": ("feature-agents",),
    "test-feature-other": ("feature-other",),
    "test-core-hub": ("core-hub",),
    "test-core-other": ("core-other",),
    "test-modules": ("module",),
    "test-app-debug-shots": ("app-debug-shots",),
    "test-app-debug-core-1": ("app-debug-core-1",),
    "test-app-debug-core-2": ("app-debug-core-2",),
    "test-app-release-shots": ("app-release-shots",),
    "test-app-release-core-1": ("app-release-core-1",),
    "test-app-release-core-2": ("app-release-core-2",),
    "test-platform-spacepro": ("platform-other",),
    "core-alone-test-shots": (),
    "core-alone-test-core-1": (),
    "core-alone-test-core-2": (),
    "core-alone-lint": (),
    "hub-edition-core-only": (),
    "hub-edition-full": (),
}
LANES = ("full", *PARTS)
DEDICATED_LINT_FEATURES = {
    "lint-feature-chat": (":feature:chat",),
    "lint-feature-settings": (":feature:settings",),
    "lint-feature-agents": (":feature:agents",),
    "lint-feature-assistant": (":feature:assistant",),
}
SHARDED_TEST_FEATURES = {
    "feature-chat-shots-1": (":feature:chat", ":feature:chat:testDebugUnitTestShotsA"),
    "feature-chat-shots-2": (":feature:chat", ":feature:chat:testDebugUnitTestShotsB"),
    "feature-chat-core-1": (":feature:chat", ":feature:chat:testDebugUnitTestCoreA"),
    "feature-chat-core-2": (":feature:chat", ":feature:chat:testDebugUnitTestCoreB"),
    "feature-settings-shots-1": (":feature:settings", ":feature:settings:testDebugUnitTestShotsA"),
    "feature-settings-shots-2": (":feature:settings", ":feature:settings:testDebugUnitTestShotsB"),
    "feature-settings-core-1": (":feature:settings", ":feature:settings:testDebugUnitTestCoreA"),
    "feature-settings-core-2": (":feature:settings", ":feature:settings:testDebugUnitTestCoreB"),
    "feature-assistant-shots-1": (":feature:assistant", ":feature:assistant:testDebugUnitTestShotsA"),
    "feature-assistant-shots-2": (":feature:assistant", ":feature:assistant:testDebugUnitTestShotsB"),
    "feature-assistant-core": (":feature:assistant", ":feature:assistant:testDebugUnitTestCore"),
}
DEDICATED_TEST_FEATURES = {
    "feature-agents": (":feature:agents",),
}
DEDICATED_TEST_CORES = {
    "core-hub": (":core:hub",),
}
ANDROID_LINT_PLUGIN = re.compile(
    r'id\(\s*"(?:persona\.android\.(?:application|library)|com\.android\.(?:application|library|lint))"\s*\)'
)
JVM_ONLY_PLUGIN = re.compile(r'id\(\s*"persona\.jvm\.library"\s*\)')
TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|[A-Za-z_][A-Za-z_0-9]*|\S')
GUARD = ":app:moduleGuard"
PROJECT = re.compile(r":[A-Za-z0-9_-]+(?::[A-Za-z0-9_-]+)*\Z")


def tokens(source):
    """Skip Kotlin comments without mistaking comment markers inside strings."""
    index = 0
    while index < len(source):
        if source[index].isspace():
            index += 1
        elif source.startswith("//", index):
            end = source.find("\n", index)
            index = len(source) if end < 0 else end + 1
        elif source.startswith("/*", index):
            depth = 1
            index += 2
            while depth and index < len(source):
                if source.startswith("/*", index):
                    depth += 1
                    index += 2
                elif source.startswith("*/", index):
                    depth -= 1
                    index += 2
                else:
                    index += 1
            if depth:
                raise ValueError("Unterminated Kotlin comment")
        elif source.startswith('"""', index):
            end = source.find('"""', index + 3)
            if end < 0:
                raise ValueError("Unterminated Kotlin raw string")
            yield source[index:end + 3]
            index = end + 3
        else:
            match = TOKEN.match(source, index)
            yield match.group()
            index = match.end()


def modules(source):
    """Accept literal include lists; fail closed on computed project declarations.

    This is not a Kotlin evaluator. Expressions, interpolation and malformed include
    lists must be supported explicitly before sharded CI can claim full coverage.
    includeBuild is intentionally separate, as in the original root `test` selector.
    """
    parts = list(tokens(source))
    projects = []
    for index, token in enumerate(parts):
        if token != "include":
            continue
        cursor = index + 1
        if cursor >= len(parts) or parts[cursor] != "(":
            raise ValueError("Expected a literal include(...) project declaration")
        cursor += 1
        count = 0
        while cursor < len(parts) and parts[cursor] != ")":
            literal = parts[cursor]
            if not (literal.startswith('"') and literal.endswith('"')):
                raise ValueError("Computed include declarations are not supported")
            project = literal[1:-1]
            if not PROJECT.fullmatch(project):
                raise ValueError("Invalid or computed project path in include declaration")
            projects.append(project)
            count += 1
            cursor += 1
            if cursor < len(parts) and parts[cursor] == ",":
                cursor += 1
            elif cursor >= len(parts) or parts[cursor] != ")":
                raise ValueError("Expected comma or closing parenthesis in include declaration")
        if cursor >= len(parts) or not count:
            raise ValueError("Empty or unterminated include declaration")
    if not projects:
        raise ValueError("No included Android projects found")
    return sorted(set(projects))


def lintable_modules(projects, android_root=None):
    """Return every included project that defines an Android lint task; fail closed on unknown build scripts."""
    if android_root is None:
        return list(projects)
    android_root = Path(android_root)
    result = []
    for project in projects:
        build_file = android_root.joinpath(*project.lstrip(":").split(":")) / "build.gradle.kts"
        if not build_file.is_file():
            raise ValueError(f"Missing build.gradle.kts for included project {project}")
        text = build_file.read_text()
        if ANDROID_LINT_PLUGIN.search(text):
            result.append(project)
        elif JVM_ONLY_PLUGIN.search(text):
            continue
        else:
            raise ValueError(f"Cannot determine whether {project} defines an Android lint task")
    return result


def test_part(project):
    if project.startswith(":core:"):
        return "core"
    if project.startswith(":feature:"):
        return "feature"
    if project.startswith(":module:"):
        return "module"
    # App, platform and every new top-level module belong to this fallback part.
    return "platform-app"


def part_tasks(projects, part, *, lint_projects=None):
    if part.startswith("lint-"):
        targets = projects if lint_projects is None else lint_projects
        if part in DEDICATED_LINT_FEATURES:
            wanted = set(DEDICATED_LINT_FEATURES[part])
            return [project + ":lint" for project in targets if project in wanted]
        if part == "lint-feature-other":
            dedicated = {project for group in DEDICATED_LINT_FEATURES.values() for project in group}
            return [
                project + ":lint"
                for project in targets
                if test_part(project) == "feature" and project not in dedicated
            ]
        if part == "lint-app":
            return [":app:lint"] if ":app" in targets else []
        if part == "lint-spacepro":
            return [":spacepro:lint"] if ":spacepro" in targets else []
        if part == "lint-platform":
            return [
                project + ":lint"
                for project in targets
                if test_part(project) == "platform-app" and project not in {":app", ":spacepro"}
            ]
        bucket = part[len("lint-"):]
        return [project + ":lint" for project in targets if test_part(project) == bucket]
    if part == "build":
        # The debug APK proves the app still assembles; the module guard keeps core projects off :module:*
        # (docs/android/android.md "Modules").
        return [":app:assembleDebug", GUARD]
    if part in SHARDED_TEST_FEATURES:
        project, task = SHARDED_TEST_FEATURES[part]
        return [task] if project in projects else []
    if part in DEDICATED_TEST_FEATURES:
        wanted = set(DEDICATED_TEST_FEATURES[part])
        return [project + ":test" for project in projects if project in wanted]
    if part == "feature-other":
        dedicated = {project for group in DEDICATED_TEST_FEATURES.values() for project in group} | {
            project for project, _ in SHARDED_TEST_FEATURES.values()
        }
        return [
            project + ":test"
            for project in projects
            if test_part(project) == "feature" and project not in dedicated
        ]
    if part in DEDICATED_TEST_CORES:
        wanted = set(DEDICATED_TEST_CORES[part])
        return [project + ":test" for project in projects if project in wanted]
    if part == "core-other":
        dedicated = {project for group in DEDICATED_TEST_CORES.values() for project in group}
        return [
            project + ":test"
            for project in projects
            if test_part(project) == "core" and project not in dedicated
        ]
    if part == "app-debug-shots":
        return [":app:testDebugUnitTestShots"] if ":app" in projects else []
    if part == "app-debug-core-1":
        return [":app:testDebugUnitTestCoreA"] if ":app" in projects else []
    if part == "app-debug-core-2":
        return [":app:testDebugUnitTestCoreB"] if ":app" in projects else []
    if part == "app-release-shots":
        return [":app:testReleaseUnitTestShots"] if ":app" in projects else []
    if part == "app-release-core-1":
        return [":app:testReleaseUnitTestCoreA"] if ":app" in projects else []
    if part == "app-release-core-2":
        return [":app:testReleaseUnitTestCoreB"] if ":app" in projects else []
    if part == "platform-other":
        return [
            project + ":test"
            for project in projects
            if test_part(project) == "platform-app" and project != ":app"
        ]
    # The per-project test lifecycle task includes all variants (not only Debug),
    # and works for JVM modules too. No test filters or exclusions are introduced.
    return [project + ":test" for project in projects if test_part(project) == part]


def tasks(source, lane, android_root=None):
    if lane not in LANES:
        raise ValueError("Unknown Android CI lane: " + lane)
    projects = modules(source)
    if lane == "full":
        return ["lint", "test", ":app:assembleDebug", GUARD]
    needs_lint = any(part.startswith("lint-") for part in PARTS[lane])
    lint_projects = lintable_modules(projects, android_root) if needs_lint else None
    return [
        task
        for part in PARTS[lane]
        for task in part_tasks(projects, part, lint_projects=lint_projects)
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--settings", type=Path, default=Path(__file__).resolve().parents[2] / "android/settings.gradle.kts")
    parser.add_argument("--lane", choices=LANES, required=True)
    args = parser.parse_args()
    try:
        selected = tasks(args.settings.read_text(), args.lane, android_root=args.settings.parent)
    except (OSError, ValueError) as error:
        parser.exit(1, "Android CI shards: FAILED (" + str(error) + ")\n")
    for task in selected:
        print(task)


if __name__ == "__main__":
    main()
