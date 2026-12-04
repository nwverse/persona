import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync, statSync } from 'node:fs';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const repoRoot = fileURLToPath(new URL('../..', import.meta.url));
const scriptPath = fileURLToPath(new URL('../../scripts/ci/harmony-native.sh', import.meta.url));
const workflowPath = fileURLToPath(new URL('../../.github/workflows/harmony-native.yml', import.meta.url));
const testPath = fileURLToPath(import.meta.url);

const USER_HOME_PREFIX = new RegExp('/' + 'Users/');

function runScript(args, extraEnv = {}) {
  const env = { ...process.env, ...extraEnv };
  const result = spawnSync('bash', [scriptPath, ...args], {
    cwd: repoRoot,
    env,
    encoding: 'utf8',
    timeout: 30_000,
  });
  assert.ifError(result.error);
  return result;
}

test('harmony-native.sh is executable, passes bash -n, and contains no personal home paths', () => {
  const mode = statSync(scriptPath).mode;
  assert.notEqual(mode & 0o111, 0, 'scripts/ci/harmony-native.sh must be executable');

  const syntax = spawnSync('bash', ['-n', scriptPath], {
    cwd: repoRoot,
    encoding: 'utf8',
    timeout: 10_000,
  });
  assert.ifError(syntax.error);
  assert.equal(syntax.status, 0, syntax.stderr);

  for (const [label, file] of [
    ['scripts/ci/harmony-native.sh', scriptPath],
    ['.github/workflows/harmony-native.yml', workflowPath],
    ['harmony/tests/wave35b-ci-gate.test.mjs', testPath],
  ]) {
    const content = readFileSync(file, 'utf8');
    assert.equal(USER_HOME_PREFIX.test(content), false, `${label} must not contain personal home directory paths`);
  }
});

test('harmony-native.sh --dry-run prints planned verification stages and debug HAP build', () => {
  const result = runScript(['--dry-run']);
  assert.equal(result.status, 0, result.stderr + result.stdout);
  const out = result.stdout;
  assert.match(out, /HarmonyOS Node host tests/);
  assert.match(out, /HarmonyOS domain fixture suite/);
  assert.match(out, /test_wire_schema\.py/);
  assert.match(out, /test_locale_set_parity\.py/);
  assert.match(out, /test_path_case\.py/);
  assert.match(out, /test_harmony_core\.py/);
  assert.match(out, /test_doc_paths\.py/);
  assert.match(out, /cross_client_tracking\.py --check/);
  assert.match(out, /privacy_check\.py/);
  assert.match(out, /rm -rf harmony\/entry\/\.cxx/);
  assert.match(out, /hvigorw --no-daemon assembleHap -p product=default -p buildMode=debug --no-parallel/);
  assert.doesNotMatch(out, /buildMode=release/);
});

test('harmony-native.sh --host-only --dry-run and --skip-hap --dry-run skip HAP builds', () => {
  for (const flag of ['--host-only', '--skip-hap']) {
    const result = runScript([flag, '--dry-run']);
    assert.equal(result.status, 0, result.stderr + result.stdout);
    assert.match(result.stdout, /HarmonyOS Node host tests/);
    assert.match(result.stdout, /privacy_check\.py/);
    assert.doesNotMatch(result.stdout, /hvigorw/);
    assert.doesNotMatch(result.stdout, /assembleHap/);
  }
});

test('harmony-native.sh --release --dry-run includes both debug and unsigned release HAP builds', () => {
  const result = runScript(['--release', '--dry-run']);
  assert.equal(result.status, 0, result.stderr + result.stdout);
  assert.match(result.stdout, /hvigorw --no-daemon assembleHap -p product=default -p buildMode=debug --no-parallel/);
  assert.match(result.stdout, /hvigorw --no-daemon assembleHap -p product=default -p buildMode=release --no-parallel/);
});

test('harmony-native.sh --emulators --dry-run plans the optional emulator smoke stage', () => {
  const result = runScript(['--emulators', '--dry-run']);
  assert.equal(result.status, 0, result.stderr + result.stdout);
  assert.match(result.stdout, /HarmonyOS emulator tri-device smoke/);
});

test('harmony-native.sh fails closed on unknown CLI flags', () => {
  const result = runScript(['--definitely-unknown-flag']);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /unknown option: --definitely-unknown-flag/);
});

test('harmony-native.yml enforces opt-in self-hosted triggers and non-blocking PR skip guard', () => {
  const raw = readFileSync(workflowPath, 'utf8');
  assert.match(raw, /^name:\s*HarmonyOS Native CI/m);
  assert.match(raw, /workflow_dispatch:/);
  assert.match(raw, /build_release:/);
  assert.match(raw, /run_emulators:/);
  assert.match(raw, /pull_request:/);
  assert.match(raw, /concurrency:/);
  assert.match(raw, /cancel-in-progress:\s*true/);
  assert.match(raw, /timeout-minutes:\s*\d+/);
  assert.match(raw, /runs-on:\s*\[self-hosted,\s*macOS,\s*arm64,\s*deveco\]/);
  assert.match(
    raw,
    /if:\s*github\.event_name == 'workflow_dispatch' \|\| contains\(github\.event\.pull_request\.labels\.\*\.name, 'harmony-native'\)/,
  );
  assert.match(raw, /scripts\/ci\/harmony-native\.sh/);
  assert.match(raw, /if:\s*failure\(\)/);
  assert.match(raw, /actions\/upload-artifact@v4/);

  const hasPyYaml = spawnSync('python3', ['-c', 'import yaml'], { encoding: 'utf8' });
  if (hasPyYaml.status === 0) {
    const check = spawnSync(
      'python3',
      [
        '-c',
        `import json, sys, yaml
doc = yaml.safe_load(sys.stdin.read())
on = doc.get('on') or doc.get(True)
assert 'workflow_dispatch' in on, on
assert 'pull_request' in on, on
inputs = on['workflow_dispatch']['inputs']
assert set(inputs) == {'build_release', 'run_emulators'}
assert inputs['build_release']['type'] == 'boolean'
assert inputs['run_emulators']['type'] == 'boolean'
job = doc['jobs']['harmony-native']
assert "contains(github.event.pull_request.labels.*.name, 'harmony-native')" in job['if']
assert job['runs-on'] == ['self-hosted', 'macOS', 'arm64', 'deveco']
print(json.dumps({'ok': True}))`,
      ],
      { input: raw, encoding: 'utf8' },
    );
    assert.equal(check.status, 0, check.stderr + check.stdout);
  }
});
