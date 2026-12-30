import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'

const ID = '11111111-2222-4333-8444-555555555555', CHILD = '11111111-2222-4333-8444-666666666666'
const PROJECT = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'
const session_id = `desktop-agy-${ID}`
const P = name => `AGENT_PERMISSION_PRESET_${name}`
const FLAGS = ['permission-v2', 'enable-conversation-scoped-permissions']
const notFound = method => Object.assign(new Error(`Antigravity ${method} returned HTTP 404`), { httpStatus: 404 })

// A Desktop with one conversation, whose settings live where the real one keeps them.
async function desktop(t, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-modes-'))
  const d = { flags: FLAGS, global: P('DEFAULT'), admin: {}, project: undefined, annotations: {}, writes: [], drops: false, old: false, ...opts }
  const summary = (annotations, meta = {}) => ({ trajectoryId: 't', status: 'CASCADE_RUN_STATUS_IDLE', stepCount: 1,
    lastModifiedTime: new Date().toISOString(), annotations: { ...annotations }, trajectoryMetadata: { projectId: d.project ? PROJECT : 'outside-of-project', ...meta } })
  const call = async (_, method, params) => {
    if (d.fail?.[method]) throw d.fail[method]
    switch (method) {
      case 'GetAllCascadeTrajectories': return { trajectorySummaries: {
        [ID]: summary(d.annotations), ...d.child ? { [CHILD]: summary({}, { parentConversationId: ID }) } : {} } }
      case 'GetCascadeTrajectorySteps': return { steps: [{ type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE' }] }
      case 'GetMendelFlags': if (d.old) throw notFound(method)
        return { experimentConfig: { experiments: FLAGS.map(keyString => ({ keyString, ...d.flags.includes(keyString) ? {} : { disabled: true } })) } }
      case 'GetPermissionSettings': if (d.old) throw notFound(method); return { globalPreset: d.global }
      case 'FetchAdminControls': return d.admin
      case 'ReadProjects': return { projects: params.ids.map(id => ({ id, settings: d.project })) }
      case 'UpdateConversationAnnotations':
        d.writes.push(params)
        if (!d.drops) Object.assign(d.annotations, params.annotations)
        return {}
    }
    return {}
  }
  const node = await startFakeNode(t, { strict: true })
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, discover: async () => ({}), call })
  t.after(() => { runtime.stop(); rmSync(dir, { recursive: true, force: true }) })
  runtime.start?.()
  await node.ready
  d.set = (permission_mode, extra = {}) => node.peer.call('session.modes', { session_id, permission_mode, ...extra })
  d.row = async (id = session_id) => {
    const lists = node.all('runtime.sessions').length
    runtime.sessionsChanged(0)
    await until('a new list', () => node.all('runtime.sessions').length > lists)
    return node.last('runtime.sessions').sessions.find(s => s.session_id === id)
  }
  d.presets = () => d.writes.map(w => w.annotations.permissionPreset)
  return d
}

test('a Desktop conversation switches to Turbo and back to the preset it had', async t => {
  for (const [name, own, back] of [
    ['its own preset', P('AUTO'), P('AUTO')],
    ['no preset of its own', undefined, P('UNSPECIFIED')],
  ]) await t.test(name, async t => {
    const d = await desktop(t, { annotations: own ? { permissionPreset: own } : {} })
    let row = await d.row()
    assert.equal(row.permission_mode, 'default')
    assert.deepEqual(row.capabilities.permission_modes, ['default', 'bypassPermissions'])
    assert.equal((await d.set('bypassPermissions')).permission_mode, 'bypassPermissions')
    assert.deepEqual(d.writes[0], { cascadeId: ID, annotations: { permissionPreset: P('TURBO') }, mergeAnnotations: true })
    assert.equal((await d.row()).permission_mode, 'bypassPermissions')
    assert.equal((await d.set('default')).permission_mode, 'default')
    assert.deepEqual(d.presets(), [P('TURBO'), back])
    assert.equal((await d.row()).permission_mode, 'default')
  })
})

test('a mode the conversation already runs in writes nothing', async t => {
  const d = await desktop(t)
  await d.set('default')
  d.annotations.permissionPreset = P('TURBO')
  await d.set('bypassPermissions')
  assert.deepEqual(d.writes, [])
})

test('leaving Turbo never lands in Turbo or in a preset nobody knows it had', async t => {
  const inherited = await desktop(t, { global: P('TURBO') })
  assert.equal((await inherited.row()).permission_mode, 'bypassPermissions', 'the global preset shows on a conversation without its own')
  await inherited.set('default')
  assert.deepEqual(inherited.presets(), [P('REQUEST_REVIEW')])

  const chosenInDesktop = await desktop(t, { annotations: { permissionPreset: P('TURBO') } })
  await chosenInDesktop.set('default')
  assert.deepEqual(chosenInDesktop.presets(), [P('REQUEST_REVIEW')])

  // Persona's switch, then a change in Desktop: the preset from before the first one no longer counts.
  const changed = await desktop(t, { annotations: { permissionPreset: P('AUTO') } })
  await changed.set('bypassPermissions')
  await new Promise(resolve => setTimeout(resolve, 5))
  changed.annotations.permissionPreset = P('REQUEST_REVIEW')
  await changed.row()
  changed.annotations.permissionPreset = P('TURBO')
  await changed.set('default')
  assert.deepEqual(changed.presets(), [P('TURBO'), P('REQUEST_REVIEW')])
})

test('the project preset counts before the global one, in its older form too', async t => {
  for (const [project, global, mode] of [
    [{ permissionPreset: P('TURBO') }, P('DEFAULT'), 'bypassPermissions'],
    [{ autoExecutionPolicy: 'CASCADE_COMMANDS_AUTO_EXECUTION_EAGER' }, P('DEFAULT'), 'bypassPermissions'],
    [{ sandboxMode: true }, P('TURBO'), 'default'],
    [{}, P('TURBO'), 'bypassPermissions'],
  ]) assert.equal((await (await desktop(t, { project, global })).row()).permission_mode, mode, JSON.stringify(project))
})

test('a change Desktop does not report back is an error', async t => {
  const d = await desktop(t, { drops: true })
  await assert.rejects(d.set('bypassPermissions'), { code: 'modes_unsupported', data: { reason: 'desktop_modes_not_applied' } })
  assert.equal((await d.row()).permission_mode, 'default')
})

test('a Desktop that cannot switch one conversation offers no mode and says why', async t => {
  for (const [name, opts, reason] of [
    ['an older version', { old: true }, 'desktop_modes_outdated'],
    ['the feature is off', { flags: ['permission-v2'] }, 'desktop_modes_outdated'],
    ['the organization caps it', { admin: { adminControlsApplicable: true, agentControls: { maxPermissionPreset: P('DEFAULT') } } }, 'desktop_modes_managed'],
    ['the organization locks it', { admin: { adminControlsApplicable: true, agentControls: { permissionPresetLocked: true } } }, 'desktop_modes_managed'],
  ]) await t.test(name, async t => {
    const d = await desktop(t, opts), row = await d.row()
    assert.deepEqual(row.capabilities, { modes: false })
    assert.equal(row.permission_mode, undefined)
    await assert.rejects(d.set('bypassPermissions'), { code: 'modes_unsupported', data: { reason } })
    assert.deepEqual(d.writes, [])
  })
  const silent = await desktop(t, { fail: { GetPermissionSettings: new Error('timed out') } })
  assert.deepEqual((await silent.row()).capabilities, { modes: false })
  await assert.rejects(silent.set('bypassPermissions'), /timed out/)
  assert.deepEqual(silent.writes, [])
})

test('other modes, other settings, sub-agents and archived conversations are refused before any write', async t => {
  const d = await desktop(t, { child: true })
  for (const mode of ['acceptEdits', 'plan', 'auto', '', undefined]) await assert.rejects(d.set(mode), { code: 'modes_unsupported' })
  for (const extra of [{ model: 'm' }, { effort: 'high' }, { assistant: true }, { guest_policy: {} }, { inbox_policy: {} }]) {
    await assert.rejects(d.set('bypassPermissions', extra), { code: 'modes_unsupported' })
  }
  assert.deepEqual((await d.row(`desktop-agy-${CHILD}`)).capabilities, { modes: false })
  await assert.rejects(d.set('bypassPermissions', { session_id: `desktop-agy-${CHILD}` }), { code: 'modes_unsupported' })
  d.annotations.archived = true
  await assert.rejects(d.set('bypassPermissions'), { code: 'cancelled' })
  assert.deepEqual(d.writes, [])
})
