// Opt-in cross-reader check. Go files the original to-dos itself; Swift receives only filed
// facts. HarmonyOS reads the hub answer, not a second client-side implementation of the rules.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
const root = realpathSync(new URL('../../../', import.meta.url));
const tests = join(root, 'native/app-core/tests');
const raw = readFileSync(0);
const { filed, lists, held } = JSON.parse(raw);
const options = { cwd: root, timeout: 600000, maxBuffer: 32 * 1024 * 1024 };
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'counts-scope-types-'));
try {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'inputs.json'), raw);
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/assistant/todo/projection/native_counts_scope_types_test.go')]:
      join(tests, 'todo_counts_pref_scope_file_types_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNativeCountsScopeTypes$', './internal/assistant/todo/projection'],
  { ...options, env: { ...process.env, PERSONA_COUNTS_SCOPE_TYPES_DIR: dir }, stdio: ['ignore', 2, 2] });
  const go = JSON.parse(readFileSync(join(dir, 'go.json'), 'utf8'));

  // TodoFiling below the struct depends on the app. Use the unmodified type and fallback,
  // not a local copy of their fields or counting code, and fail if the source boundary moves.
  const apple = join(root, 'apple/Persona/Features/Todos/Model');
  const wire = join(root, 'apple/Packages/PersonaWire/Sources/PersonaWire');
  const definition = readFileSync(join(apple, 'TodoFiling.swift'), 'utf8').match(/^[\s\S]*?nonisolated struct TodoFiled: [\s\S]*?\n}\n/);
  assert.ok(definition, 'missing TodoFiled declaration');
  writeFileSync(join(dir, 'TodoFiled.swift'), definition[0]);
  const swiftc = process.env.SWIFTC_BIN || 'swiftc';
  const object = join(dir, 'PersonaWire.o');
  execFileSync(swiftc, ['-whole-module-optimization', '-parse-as-library', '-emit-object', '-emit-module',
    '-module-name', 'PersonaWire', '-emit-module-path', join(dir, 'PersonaWire.swiftmodule'), '-o', object,
    ...['IDsWire.swift', 'JSONValue.swift', 'TodoViewWire.swift'].map(file => join(wire, file))], options);
  const program = join(dir, 'counts');
  execFileSync(swiftc, ['-parse-as-library', '-I', dir, object, join(dir, 'TodoFiled.swift'),
    join(apple, 'TodoCountsFallback.swift'), join(tests, 'TodoCountsReplay.swift'), '-o', program], options);
  const swift = JSON.parse(execFileSync(program, [], { ...options, input: JSON.stringify([...filed, ...lists, ...held]) }));
  assert.equal(swift.length, go.lists.length + go.held.length);
  assert.equal(go.held.length, held.length);
  // Apple does not lift a step's separate decision onto a held carrier. Keep both
  // independent answers for those cases; Rust compares each with its matching reader.
  go.apple = swift.slice(go.lists.length);
  for (const [i, { counts, places }] of go.lists.entries()) {
    assert.deepEqual(swift[i].counts, counts, `Swift vs Go counts ${i}`);
    const parts = places.filter(p => p.kind === 'project' && p.needs_you > 0).map(p => [p.project, p.needs_you]);
    assert.deepEqual(swift[i].projects, Object.fromEntries(parts), `Swift vs Go project needs ${i}`);
  }
  // Load the ArkTS hooks only for the reader, after the batch and toolchain subprocesses.
  await import('../../../harmony/tests/core-host/native-core-loader.mjs');
  const { TodoHubCounts } = await import('../../../harmony/entry/src/main/ets/models/TodoHubView.ets');
  for (const [i, answer] of [...go.lists, ...go.held, ...go.merged].entries()) {
    const read = TodoHubCounts.read(answer);
    assert.ok(read, `HarmonyOS rejected counts ${i}`);
    assert.deepEqual({ open: read.open, needs_you: read.choiceCount('needs_you'), in_progress: read.choiceCount('in_progress'),
      sections: Object.fromEntries(read.sections) }, answer.counts, `HarmonyOS vs Go counts ${i}`);
  }
  process.stdout.write(JSON.stringify(go));
} finally {
  rmSync(dir, { recursive: true, force: true });
}
