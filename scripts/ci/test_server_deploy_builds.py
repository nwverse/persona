"""scripts/ci/server.sh's build-deploy lanes build what scripts/deploy/deploy.sh builds (#18593): the same targets and
programs, with server/build-tags.txt and CGO_ENABLED=0. Both scripts run here with a `go` that only records its calls."""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402
import host_bash  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
TAGS = (ROOT / "server/build-tags.txt").read_text(encoding="utf-8").strip()
RECORD = r'printf "%s/%s|%s|%s\n" "${GOOS:-host}" "${GOARCH:-host}" "${CGO_ENABLED:-unset}" "$*" >> "$GO_CALLS"'
# What deploy.sh's build_go calls besides run_go_builds, and the state the lines before it set.
DEPLOY_STUBS = """set -euo pipefail
prepare_build_outputs() { :; }
prepare_build_output() { :; }
adhoc_identifiers() { :; }
go() { [ "$1" = build ] || return 0; %s; }
go_jobs=1 VERSION=test LDFLAGS=-s TAGS="$(cat build-tags.txt)"
""" % RECORD
HOSTED = ("build-deploy-linux", "build-deploy-darwin", "build-deploy-windows")
STEP_LIMIT_SECONDS = 20 * 60


def builds(log):
    """{target: (CGO_ENABLED, tags, programs)} of the recorded go builds; a target built by several calls is merged."""
    found = {}
    for line in log.read_text(encoding="utf-8").splitlines():
        target, cgo, command = line.split("|", 2)
        words = command.split()
        if words[0] != "build":
            continue
        tags = words[words.index("-tags") + 1]
        programs = {word for word in words if word.startswith("./cmd/")}
        known = found.setdefault(target, (cgo, tags, set()))
        if known[:2] != (cgo, tags):
            raise AssertionError(f"{target} is built with different settings: {known[:2]} and {(cgo, tags)}")
        known[2].update(programs)
    return found


def deploy_builds(work, text):
    """The builds of deploy.sh's own platform lists, build_go and run_go_builds, with the split hub on each platform
    a hub can run on."""
    def function(name):
        return re.search(rf"^{name}\(\) \{{\n.*?^\}}\n", text, re.S | re.M).group(0)

    lists = re.findall(r"^(?:WINDOWS_)?PLATFORMS=\([a-z].*\)$", text, re.M)
    log = work / "deploy-calls.log"
    script = work / "deploy-builds.sh"
    script.write_text("\n".join([DEPLOY_STUBS, *lists, function("run_go_builds"), function("build_go"),
                                 'for hub_plat in "${PLATFORMS[@]}"; do staged_hub=bin/hub; build_go; done\n']),
                      encoding="utf-8")
    subprocess.run([host_bash.bash(), str(script)], cwd=ROOT / "server", env=dict(os.environ, GO_CALLS=str(log)),
                   check=True, capture_output=True, text=True, timeout=60)
    return builds(log)


class ServerDeployBuilds(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="persona-deploy-builds-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        for name in ("scripts/ci/server.sh", "scripts/ci/common.sh", "scripts/ci/run.py", "scripts/test/go_trimpath.sh",
                     "server/build-tags.txt"):
            (self.root / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(ROOT / name, self.root / name)
        (self.root / "bin").mkdir()
        fake_exe.write(self.root / "bin/go", f"#!/usr/bin/env bash\n{RECORD}\n")
        self.log = self.root / "go-calls.log"

    def lane(self, name):
        self.log.write_text("", encoding="utf-8")
        env = dict(os.environ, GO_CALLS=str(self.log), CI_BUILD_TAGS_PROCS="4",
                   PATH=str(self.root / "bin") + os.pathsep + os.environ["PATH"])
        for variable in ("GOOS", "GOARCH", "CGO_ENABLED", "PERSONA_CI_SOURCE_ROOT"):
            env.pop(variable, None)
        result = subprocess.run([host_bash.bash(), str(self.root / "scripts/ci/server.sh"), name], cwd=self.root, env=env,
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for line in self.log.read_text(encoding="utf-8").splitlines():
            if "|build " in line:
                self.assertIn("|build -p 4 ", line)  # CI_BUILD_TAGS_PROCS bounds every target's build
        return builds(self.log)

    def test_the_lane_builds_every_target_and_program_deploy_sh_builds(self):
        deployed = deploy_builds(self.root, (ROOT / "scripts/deploy/deploy.sh").read_text(encoding="utf-8"))
        self.assertEqual(set(deployed), {f"{goos}/{goarch}" for goos in ("linux", "darwin", "windows")
                                         for goarch in ("amd64", "arm64")})
        built = self.lane("build-deploy")
        self.assertEqual(set(built), set(deployed))
        for target, (cgo, tags, programs) in deployed.items():
            with self.subTest(target=target):
                self.assertEqual((cgo, tags), ("0", TAGS))
                self.assertEqual(built[target][:2], (cgo, tags))
                # Named, not only matched by ./cmd/...: the pattern skips a program no file of which fits the target.
                self.assertEqual(built[target][2] - {"./cmd/..."}, programs)
                self.assertIn("./cmd/...", built[target][2])

    def test_the_hosted_lanes_split_the_six_targets_by_os(self):
        job = yaml.safe_load((ROOT / ".github/workflows/server-test.yml").read_text(encoding="utf-8"))["jobs"]["build"]
        shard = job["strategy"]["matrix"]["shard"]
        for matrix in re.findall(r"'(\[.*?\])'", shard):  # with the test shards, and CI's routine dispatch
            self.assertEqual(tuple(name for name in json.loads(matrix) if "deploy" in name), HOSTED)
        whole, split = self.lane("build-deploy"), {}
        for name in HOSTED:
            part = self.lane(name)
            self.assertEqual({target.split("/")[0] for target in part}, {name.removeprefix("build-deploy-")})
            split.update(part)
        self.assertEqual(split, whole)

    def test_each_hosted_lane_ends_within_twenty_minutes(self):
        (self.root / "scripts/ci/common.sh").write_text(
            'ci_run() { printf "%s\\t%s\\n" "$2" "$1" >> "$GO_CALLS"; }\n', encoding="utf-8")
        for name in HOSTED:
            with self.subTest(lane=name):
                self.log.write_text("", encoding="utf-8")
                subprocess.run([host_bash.bash(), str(self.root / "scripts/ci/server.sh"), name], cwd=self.root, check=True,
                               env=dict(os.environ, GO_CALLS=str(self.log), GOFLAGS=""), capture_output=True, timeout=60)
                rows = [line.split("\t") for line in self.log.read_text(encoding="utf-8").splitlines()]
                self.assertEqual(len(rows), 2, rows)
                self.assertLessEqual(sum(int(seconds) for seconds, _ in rows), STEP_LIMIT_SECONDS)

    def test_a_failed_target_fails_the_lane(self):
        fake_exe.write(self.root / "bin/go", '#!/usr/bin/env bash\n[ "${GOARCH:-}" != arm64 ] || exit 7\n')
        env = dict(os.environ, PATH=str(self.root / "bin") + os.pathsep + os.environ["PATH"])
        env.pop("PERSONA_CI_SOURCE_ROOT", None)
        result = subprocess.run([host_bash.bash(), str(self.root / "scripts/ci/server.sh"), "build-deploy"], cwd=self.root,
                                env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
        self.assertIn("Deploy programs (linux/arm64)", result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
