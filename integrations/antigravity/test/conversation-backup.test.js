import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { BACKUP_DIR_NAME, createConversationBackups } from '../lib/conversation-backup.js'
import { toAgyId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

// agy keeps only its newest conversations and deletes older ones; Persona keeps one copy of each assistant
// conversation's store and copies it back when agy deleted it (#24933).
const RAW = '11111111-2222-4333-8444-555555555555'

function setup(t) {
  const agyDir = mkdtempSync(join(tmpdir(), 'agy-conv-backup-'))
  t.after(() => rmSync(agyDir, { recursive: true, force: true }))
  const logs = []
  const backups = createConversationBackups({ agyDir, log: (m) => logs.push(m) })
  const store = join(agyDir, 'conversations', `${RAW}.db`)
  const backup = join(agyDir, BACKUP_DIR_NAME, RAW, `${RAW}.db`)
  mkdirSync(join(agyDir, 'conversations'), { recursive: true })
  return { agyDir, backups, store, backup, logs }
}

test('backup copies the store and its sidecars into one atomic copy per conversation', async (t) => {
  const { agyDir, backups, store, backup } = setup(t)
  writeFileSync(store, 'v1')
  writeFileSync(`${store}-wal`, 'wal1')
  writeFileSync(`${store}-shm`, 'shm1')
  assert.equal(await backups.backup(RAW), true)
  assert.equal(readFileSync(backup, 'utf8'), 'v1')
  assert.equal(readFileSync(`${backup}-wal`, 'utf8'), 'wal1')
  assert.equal(readFileSync(`${backup}-shm`, 'utf8'), 'shm1')
  // The next turn replaces the copy; sidecars agy no longer has go with it.
  writeFileSync(store, 'v2')
  rmSync(`${store}-wal`)
  rmSync(`${store}-shm`)
  assert.equal(await backups.backup(RAW), true)
  assert.equal(readFileSync(backup, 'utf8'), 'v2')
  assert.equal(existsSync(`${backup}-wal`), false)
  assert.equal(existsSync(`${backup}-shm`), false)
  // Only the conversation's own directory is left: no temporary or old copies.
  assert.deepEqual(readdirSync(join(agyDir, BACKUP_DIR_NAME)), [RAW])
})

test('backup never replaces a good copy with nothing, and ignores ids that are not conversation ids', async (t) => {
  const { backups, store, backup } = setup(t)
  writeFileSync(store, 'kept')
  await backups.backup(RAW)
  rmSync(store)
  assert.equal(await backups.backup(RAW), false)
  assert.equal(readFileSync(backup, 'utf8'), 'kept')
  assert.equal(await backups.backup('../escape'), false)
  assert.equal(backups.restore('../escape'), false)
})

test('scheduled backups of one conversation coalesce and settle', async (t) => {
  const { backups, store, backup } = setup(t)
  writeFileSync(store, 'one')
  backups.schedule(RAW)
  writeFileSync(store, 'two')
  backups.schedule(RAW)
  backups.schedule(RAW)
  await backups.idle()
  assert.equal(readFileSync(backup, 'utf8'), 'two')
})

test('restore copies the backup back only when agy no longer has the store', async (t) => {
  const { backups, store, logs } = setup(t)
  writeFileSync(store, 'saved')
  writeFileSync(`${store}-wal`, 'saved wal')
  await backups.backup(RAW)
  assert.equal(backups.restore(RAW), false, 'a store that is there is left alone')
  rmSync(store)
  rmSync(`${store}-wal`)
  writeFileSync(`${store}-shm`, 'stale shm')
  assert.equal(backups.present(RAW), false)
  assert.equal(backups.restore(RAW), true)
  assert.equal(readFileSync(store, 'utf8'), 'saved')
  assert.equal(readFileSync(`${store}-wal`, 'utf8'), 'saved wal')
  assert.equal(existsSync(`${store}-shm`), false, 'a stale -shm is dropped, SQLite rebuilds it')
  assert.ok(logs.some((line) => line.includes('restored')))
})

test('restore without a backup does nothing', (t) => {
  const { backups, store } = setup(t)
  assert.equal(backups.has(RAW), false)
  assert.equal(backups.restore(RAW), false)
  assert.equal(existsSync(store), false)
})

const fake = fileURLToPath(new URL('./fake-acp-policy.mjs', import.meta.url))

test('an assistant conversation is backed up after each turn; other conversations are not', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-conv-backup-runtime-'))
  const binary = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  writeFileSync(record, '')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${fake}' --record '${record}' "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const agyDir = join(home, 'agy-data')
  const runtime = createAgyRuntime({ home, agyDir, agyBin: binary, personadBin: binary, socketPath: node.path, log: () => {}, coldStartGateMs: 0 })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const start = async (params) => (await node.peer.call('session.start', { cwd: home, ...params })).session.session_id
  const storeOf = (session) => join(agyDir, 'conversations', `${toAgyId(session)}.db`)
  const backupOf = (session) => join(agyDir, BACKUP_DIR_NAME, toAgyId(session), `${toAgyId(session)}.db`)

  const assistant = await start({ assistant: true })
  const other = await start({})
  mkdirSync(join(agyDir, 'conversations'), { recursive: true })
  for (const [index, text] of ['first turn', 'second turn'].entries()) {
    writeFileSync(storeOf(assistant), text)
    writeFileSync(storeOf(other), text)
    await node.peer.call('session.send', { session_id: assistant, assistant: true, text })
    await node.peer.call('session.send', { session_id: other, text })
    await until('both turns ended', () => calls().filter((entry) => entry.ended === toAgyId(assistant)).length === index + 1 &&
      calls().filter((entry) => entry.ended === toAgyId(other)).length === index + 1)
    await until('assistant backed up', () => existsSync(backupOf(assistant)) && readFileSync(backupOf(assistant), 'utf8') === text)
  }
  await runtime.stop() // waits for scheduled backups
  assert.equal(existsSync(backupOf(other)), false)
})
