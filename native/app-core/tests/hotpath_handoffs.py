"""Frozen lookup, evidence, preset, handoff, history and card batches for all four hosts (#53494).

Use the projection procedure in native/app-core/README.md. Each item is one real reader call;
windows and bursts do not imply a new batch API. Only inputs cross the boundary.
"""
import json
from pathlib import Path

HERE = Path(__file__).resolve().parent
COUNTS = dict(people_lookup_bounds=30, main_chat_background=46, onboard_presets=7,
              preview_handoff=36, plan_continuation=37, persona_cards=4)
BATCHES = {
    'people_lookup_bounds': ('cases', 'href256', 'client1024', 'providers128', 'limits'),
    'main_chat_background': ('cases', 'rounds512', 'receipts128', 'metadata512', 'reply128k'),
    'onboard_presets': ('cases', 'catalog256', 'before1024', 'escaped'),
    'preview_handoff': ('cases', 'blocked256', 'pages256', 'limits', 'payload128k'),
    'plan_continuation': ('cases', 'pages64', 'history256', 'wave1024', 'retry512', 'replacement256'),
    'persona_cards': ('cases', 'poll64', 'mixed512', 'muted512', 'owner1024'),
}
ROOT = 'persona://person/'
KEYS = ('assistant.task_workspace_preference', 'assistant.auto_supervision_mode', 'assistant.autopull_idle_directions')
SCENARIOS = ('daily', 'development', 'multi_machine', 'read_only')


def expand(v):
    if isinstance(v, list):
        return [expand(x) for x in v]
    if isinstance(v, dict):
        if 'repeat' in v:
            return v['prefix'] + v['repeat'] * v['count']
        return {k: expand(x) for k, x in v.items()}
    return v


def fixtures(root):
    names = {}
    for suite in ('lookup_background_presets', 'handoff'):
        names.update(json.loads((HERE / f'{suite}_manifest.json').read_bytes()))
    assert names.keys() == COUNTS.keys()
    suites = {}
    for name in COUNTS:
        doc = json.loads((root / name.replace('_', '-') / 'cases.json').read_bytes())
        if name not in ('main_chat_background', 'plan_continuation'):
            assert doc['version'] == 1
        if name == 'people_lookup_bounds':
            rows = []
            for op, count in [('parse_href', 17), ('client_wire', 6), ('provider_wire', 7)]:
                group = doc[op + '_cases']
                assert len(group) == count and [r['name'] for r in group] == names[name][op]
                rows.extend(dict(input=dict(operation=op, input=expand(r['input'])), expected=expand(r['expected']))
                            for r in group)
        else:
            rows = doc['cases']
            assert [r['name'] for r in rows] == names[name]
            if name == 'main_chat_background':
                rows = [dict(input=r['evidence'], expected=r['expect']) for r in rows]
            elif name == 'onboard_presets':
                fields = ('preset', 'enabled', 'before', 'request_changes')
                rows = [dict(input={k: r[k] for k in fields if k in r},
                             expected=dict(error=r['expected_error']) if 'expected_error' in r
                             else dict(changes=r['expected'])) for r in rows]
            elif name == 'plan_continuation':
                rows = [dict(input=dict(conversation=doc['conversation'], plans=r['plans'], todos=r['todos']),
                             expected=r['expected']) for r in rows]
        suites[name] = rows
    return suites


def lookup(op, **fields):
    return dict(operation=op, input=fields)


def evidence(i, **fields):
    return dict(has_items=True, source_kind='followup', source_push='asked', source_title=f'Round {i}', **fields)


def setting(index, value):
    data = dict(kind='boolean', boolean=value) if isinstance(value, bool) else dict(kind='text', text=value)
    return dict(key=KEYS[index], value=data)


def catalog(i):
    return dict(preset=SCENARIOS[i % 4], enabled=True,
                before=[setting(2, True), setting(1, 'all'), setting(0, 'prefer-existing')],
                request_changes=[setting(1, 'outcomes'), setting(2, bool(i % 2))])


def navigation(url, origin=None, private=False):
    if origin is None:
        return dict(kind='page', url=url, allow_private=private)
    return dict(kind='blocked', url=url, origin=origin, allow_private=private)


def at(second):
    return f'2026-12-01T{second // 3600:02}:{second // 60 % 60:02}:{second % 60:02}Z'


def plan(i, tasks, conversation='main'):
    return dict(id=f'p{i}', conversation=conversation, state='started', created_at=at(i), tasks=tasks)


def page(plans, todos):
    return dict(conversation='main', plans=plans, todos=todos)


def history(n):
    # Cleared links, a final direct owner, interleaved conversations and descending link order.
    plans = [plan(i, [dict(continues='t') if i + 1 < n else dict(todo_id='t')],
                  'other' if i % 4 == 2 else 'main') for i in range(n)]
    links = [dict(session_id=f's{i}', linked_at=at(i)) for i in reversed(range(n))]
    return page(plans, [dict(id='t', agents=links)])


def fleet(n, muted=False):
    sessions, interactions = [], []
    for i in range(n):
        key = dict(machine_id=f'm{i % 4}', session_id=f's/{i}')
        sessions.append(dict(**key, assistant=i % 3 == 0, quiet=i % 3 == 1, hidden_in_agents=i % 5 == 0,
                             session_hidden=i % 13 == 0, hidden_by_directory=i % 17 == 0))
        interactions.append(dict(**key, id=f'ix{i}', kind=('question', 'permission', 'plan', 'future')[i % 4],
                                 delegating=i % 11 == 0, mirror_of='x' if i % 7 == 0 else '',
                                 answer_delivery='queued' if i % 19 == 0 else ''))
    return dict(sessions=sessions, interactions=interactions,
                muted=[f'm{i % 4}/s/{i}' for i in range(0, n, 2)] if muted else [])


def loads(name, cases):
    yield cases
    if name == 'people_lookup_bounds':
        yield [lookup('parse_href', href=ROOT + ('Team/' if i % 2 else '') + f'id-{i}%20%C3%A9') for i in range(256)]
        yield [lookup('client_wire', queries=[(ROOT if i < 512 else '') + f'user-{i % 512}' for i in range(1024)])]
        prefixes = [f'team{i}' for i in range(64)]
        yield [lookup('provider_wire', query=ROOT + str(i), prefixes=prefixes, target_source='TEAM63') for i in range(128)]
        yield [lookup('parse_href', href=ROOT + prefix + unit * n) for prefix in ('', 'a/')
               for unit in ('x', '🦀', '%F0%9F%A6%80') for n in (109, 110, 127, 128, 129)]
    elif name == 'main_chat_background':
        yield [evidence(i, reply_text='Checked', owner_quoted=i % 7 == 0) for i in range(512)]
        yield [evidence(i, ask_escalate_receipt='{"message":"ok","background":true}',
                        task_plan_receipt='{"state":"closed","needs_start":false}', task_review_verdict='accepted',
                        task_review_receipt='{"background":true,"error":" ","needs_user":false}') for i in range(128)]
        meta = {f'field{i}': [i, 'ok'] for i in range(512)}
        yield [evidence(0, task_review_verdict='accepted', task_review_receipt=json.dumps(dict(meta, background=True)))]
        yield [evidence(0, reply_text='Routine ' * 16384)]
    elif name == 'onboard_presets':
        yield [catalog(i) for i in range(256)]
        yield [dict(catalog(0), before=[setting(0, 'prefer-new')] * 1024)]
        yield [dict(catalog(0), before=[setting(0, '<&>\n"\u2028🦀' * 1024)])]
    elif name == 'preview_handoff':
        yield [navigation(f'slack://open/{i}', f'https://docs.example.org/a%20b?q={i}') for i in range(256)]
        yield [navigation(f'https://{i}.login.live.com./a?x={i}') for i in range(256)]
        yield [navigation('https://login.live.com/'.ljust(n, 'x')) for n in (8191, 8192, 8193)]
        yield [navigation('slack:' + 'x' * 131072, 'https://example.org/')]
    elif name == 'plan_continuation':
        yield [cases[i % len(cases)] for i in range(64)]
        yield [history(256)]
        yield [page([plan(0, [dict(todo_id='t')])], [dict(id='t', agents=[
            dict(session_id=f's{i}', linked_at=at(i)) for i in reversed(range(1024))])])]
        tasks = [dict(title=f'Retry item {i}', error='failed') for i in range(256)]
        tasks.extend(dict(title=f'Retry item {i}', todo_id=f't{i}') for i in range(256))
        yield [page([plan(0, tasks)], [])]
        yield [page([plan(0, [dict(todo_id=f't{i}') for i in range(256)])], [
            dict(id=f't{i}', title=f'Shared work {i // 2}', start_error='failed' if i % 2 == 0 else '')
            for i in range(256)])]
    elif name == 'persona_cards':
        yield cases * 16
        yield [fleet(512)]
        yield [fleet(512, True)]
        yield [dict(sessions=[], interactions=[dict(id=f'ix{i}', kind='question') for i in range(1024)])]


def batches(suites):
    for domain, names in BATCHES.items():
        cases = [r['input'] for r in suites[domain]]
        for name, rows in zip(names, loads(domain, cases), strict=True):
            yield f'{domain}.{name}', rows
