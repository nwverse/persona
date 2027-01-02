"""Run the original Go, HarmonyOS and Swift readers, without linking Rust or editing the server."""
import itertools
import json
import os
import runpy
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
HOST = runpy.run_path(str(HERE / 'due_decay_scroll_cases.py'))
FIXTURES = HOST['FIXTURES']
read, resolve = HOST['read'], HOST['resolve']


def due_cases():
    for case in read(FIXTURES / 'due-groups/cases.json')['cases']:
        yield {k: case[k] for k in ('zone', 'now', 'items')}
    items = [{}, {'due_date': '2026-12-05'}, {'due_at': '2026-12-05T12:00:00Z'},
             {'due_at': '2026-12-05T12:00:01Z'}, {'due_at': '2026-12-06T00:00:00Z'},
             {'due_date': '2026-12-06'}, {'due_date': '2026-12-04'}, {'open': False}]
    for triple in itertools.product(items, repeat=3):
        yield dict(zone='UTC', now='2026-12-05T12:00:00Z', items=[dict(r, id=key) for key, r in zip('cba', triple)])
    for until in ['2026-12-05T19:00:00Z', '2026-12-05T20:00:00Z', '9999-12-31T00:00:00Z']:
        yield dict(zone='America/New_York', now='2026-12-05T19:00:00Z', items=[
            dict(id='back', someday_until=until, due_date='2026-12-05'),
            dict(id='closed', someday_until=until, done_at='2026-12-01T00:00:00Z'),
            dict(id='earlier', due_at='2026-12-06T02:00:00Z', due_date='2026-12-01'), dict(id='')])


def recording_cases():
    for case in read(FIXTURES / 'attention-decay/cases.json'):
        yield {k: case[k] for k in ('config', 'now', 'events')}
    events = [dict(source_key=s, kind=k, outcome=o, at=at) for s, k, o, at in itertools.product(
        ['schedule', 'assistant'], ['routine_push', 'notify_user'], ['presented', 'acted', 'dismissed', 'timeout'],
        ['2026-01-01T23:59:59.999999999Z', '2026-01-02T01:00:00+01:00',
         '2026-02-01T00:00:00Z', '2026-02-01T00:00:00.000000001Z'])]
    yield dict(config={'assistant': None, 'assistant.attention_decay': True}, now='2026-02-01T00:00:00Z', events=events)
    for nested, dotted in itertools.product([None, False, True, 'absent'], repeat=2):
        config = {}
        if nested != 'absent':
            config['assistant'] = {'attention_decay': nested}
        if dotted != 'absent':
            config['assistant.attention_decay'] = dotted
        yield dict(config=config, now='2026-02-01T00:00:00Z', events=events)


def policy_cases():
    for case in read(FIXTURES / 'attention-decay-policy/cases.json'):
        yield {k: case[k] for k in ('config', 'notice', 'stats')}
    category = dict(source_key='assistant', kind='notify_user')
    high = dict(category, dismissed=4, ignore_rate=1.0)
    yield dict(config={'assistant': None, 'assistant.attention_decay_apply': True}, notice=category, stats=[high])
    yield dict(config={'assistant': {'attention_decay_apply': False, 'attention_decay_mode': 'unknown',
                                     'attention_decay_delivery': 'future'}}, notice=category, stats=[high])
    for switch, delivery, level, flags in itertools.product([True, 'apply', 'suggest', False, None], ['held', 'silent'],
                                                          ['', 'P0', 'P1', 'P2', 'urgent', 'future'], range(8)):
        cfg = {'assistant': {'attention_decay_apply': switch, 'attention_decay_delivery': '', 'attention_decay_mode': ''},
               'assistant.attention_decay_apply': True, 'assistant.attention_decay_mode': 'apply',
               'assistant.attention_decay_delivery': delivery}
        notice = dict(category, level=level, system=bool(flags & 1), urgent=bool(flags & 2))
        yield dict(config=cfg, notice=notice, stats=[high], restored=bool(flags & 4))
    for resolved, rate in itertools.product([-1, 0, 3, 4, 5], [None, -0.01, 0.7999999999999999, 0.8, 1.0, 1.01]):
        yield dict(config={'assistant.attention_decay_apply': True}, notice=category,
                   stats=[dict(high, source_key='schedule'), dict(category, dismissed=resolved, ignore_rate=rate), high])


def records():
    source = read(FIXTURES / 'screen-input/records.json')
    for r in source['valid'] + source['invalid']:
        yield r['hex']
    for index, value in itertools.product(range(5), range(256)):
        raw = bytearray.fromhex('c801010200aabbcc800000003f800000')
        raw[index] = value
        yield raw.hex()
    for kind, phase, momentum, dy, dx in itertools.product([0, 1], [0, 1, 2, 4, 8], range(4),
            ['00000001', '80000000', '7f7fffff', '7f800000', '7fc10000'],
            ['00000000', 'bf000000', '80000001', 'ff800000', 'ffc00001']):
        yield bytes([200, 1, kind, phase, momentum, 1, 2, 3]).hex() + dy + dx


def go_result(directory, requests):
    package = 'internal/modules/screen-share/nodescreen'
    overlay = directory / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': {
        str(ROOT / 'server' / package / 'native_due_decay_scroll_test.go'): str(HERE / 'due_decay_scroll_go_test.go')}}))
    (directory / 'requests.json').write_text(json.dumps(requests))
    subprocess.run([sys.executable, 'scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
                    '-count=1', '-overlay', overlay, '-run', '^TestNativeDueDecayScroll$', './' + package],
                   cwd=ROOT, check=True, stdout=sys.stderr, env=dict(os.environ, PERSONA_REPLAY_DIR=str(directory)))
    return read(directory / 'results.json')


def swift_result(directory, requests):
    # No SwiftUI on Linux. Compile the original two methods, their original constants and
    # the generated due types. The dictionary's opaque row payload is just its identity.
    apple = ROOT / 'apple'
    view = (apple / 'Persona/Views/Todos/TodoDueSections.swift').read_text()
    wire = apple / 'Packages/PersonaWire/Sources/PersonaWire'
    types = (wire / 'TodoBoardWire.swift').read_text()

    def extract(text, start, stop):
        left = text.index(start)
        return text[left:text.index(stop, left)]

    code = 'import Foundation\ntypealias TodoItem = String\n'
    code += extract(types, 'public nonisolated enum TodoBoardDueKey:', 'public nonisolated struct TodoBoardProjection:').rsplit('\n}', 1)[0] + '\n}\n'
    code += extract(view, 'nonisolated enum TodoDueGroups {', '    /// `sections` of the page')
    code += extract(view, '    static let grace:', '    /// The moment `next_boundary`')
    code += extract(view, '    static func wait(until', '\n}\n') + '\n}\n'
    assert 'static func sections(' in code and 'static let tries' in code
    source = directory / 'Due.swift'
    source.write_text(code)
    program = directory / 'due-scroll'
    subprocess.run([os.environ.get('SWIFTC_BIN', 'swiftc'), '-parse-as-library', wire / 'IDsWire.swift', source,
                    apple / 'Packages/PersonaInputKit/Sources/PersonaInputKit/ScrollRecord.swift',
                    HERE / 'DueScrollReplay.swift', '-o', program], check=True, cwd=ROOT, stdout=sys.stderr)
    return json.loads(subprocess.check_output([program], input=json.dumps(requests).encode()))


def checked_pairs(inputs, outputs):
    assert inputs and len(inputs) == len(outputs)
    return list(zip(inputs, outputs))


def main(directory):
    due, stats, policy, raw = list(due_cases()), list(recording_cases()), list(policy_cases()), list(records())
    resolved, fallback = map(list, zip(*(resolve(r) for r in due)))
    go = go_result(directory, dict(due=due, stats=stats, policy=policy, hex=raw))
    joins = [dict(operation='join', items=items['items'], narrowed=False, groups=answer['groups'])
             for items, answer in checked_pairs(fallback, go['due_board'])]
    for narrowed, flags in itertools.product([False, True], range(16)):
        entries = [dict(id='b', hasDue=True, done=False, failedStart=False, dueEndMs=1, dueAtMs=1),
                   dict(id='a', hasDue=False, done=bool(flags & 1), failedStart=bool(flags & 2), someday=bool(flags & 4))]
        if flags & 8:
            entries.append(dict(entries[1], hasDue=True, dueEndMs=None, dueAtMs=None))
        groups = [dict(key='newer', total_count=9, todo_ids=['a']), dict(key='overdue', total_count=7, todo_ids=['a', 'unknown', 'a']),
                  dict(key='later', total_count=3, todo_ids=['a', 'b'])]
        joins.append(dict(operation='join', groups=groups, items=entries, narrowed=narrowed))
        fallback.append(dict(operation='fallback', items=entries, now_ms=0, tomorrow_ms=86400000))
    # A usable end but missing start still belongs in the dated part of Later. JS
    # subtraction distinguishes explicit null from an absent property on mixed lists.
    base = dict(id='x', hasDue=True, done=False, failedStart=False, dueEndMs=1000)
    timed = dict(base, id='y', dueAtMs=90000000, dueEndMs=90000000, dueDayMs=86400000)
    undated = dict(base, id='z', hasDue=False)
    for fields in [{}, {'dueAtMs': None}, {'dueDayMs': 172800000}, {'dueDayMs': 172800000, 'dueAtMs': None},
                   {'dueDayMs': 86400000}, {'dueDayMs': 86400000, 'dueAtMs': None}]:
        fallback.append(dict(operation='fallback', items=[timed, undated, dict(base, **fields)], now_ms=0, tomorrow_ms=86400000))
    waits = [dict(operation='wait', boundary_ms=boundary, now_ms=0, tried=tried) for boundary, tried in
             itertools.product([None, -1, 0, 1, 21_599_999, 21_600_000, 21_600_001], range(3))]
    waits.append(dict(operation='wait', boundary_ms=0, now_ms=0, tried=3))
    swift = swift_result(directory, dict(hex=raw, join=joins, wait=waits))
    local = [dict(row, zone=due[i]['zone'] if i < len(due) else 'UTC') for i, row in enumerate(fallback)]
    ark = json.loads(subprocess.check_output(['node', HERE / 'due_readers.mjs'], cwd=ROOT,
                     input=json.dumps(dict(due=due, join=joins, fallback=local, wait=waits)).encode()))
    assert swift['wait'] == ark['due_wait']
    for sections, result in checked_pairs(swift['join'], ark['due_join']):
        assert sections == [dict(key=b['key'], count=b['displayCount'], ids=b['ids']) for b in result['buckets']]
    nonfinite = 0
    for i, (node, helper) in enumerate(checked_pairs(go['decode'], swift['decode'])):
        if node.get('error') == 'delta':
            assert helper == {'hex': raw[i][:10] + '000000' + raw[i][16:]}
            nonfinite += 1
        else:
            assert node == helper, (i, node, helper)
            if 'hex' in node:
                node.update(dy=float(node['dy']), dx=float(node['dx']))
    assert nonfinite == 640
    print(f'Swift: {len(raw) - nonfinite} common records; {nonfinite} non-finite pairs preserved by Swift, refused by Go; '
          f'{len(joins)} joins, {len(waits)} waits', file=sys.stderr)
    result = dict(stats=checked_pairs([dict(stats=row) for row in stats], go['stats']),
                  policy=checked_pairs([dict(policy=row) for row in policy], go['policy']),
                  decode=checked_pairs([dict(operation='decode', hex=s) for s in raw], go['decode']),
                  due_join=checked_pairs(joins, ark['due_join']), due_fallback=checked_pairs(fallback, ark['due_fallback']),
                  due_wait=checked_pairs(waits, ark['due_wait']))
    for row in go['stats']:
        for stat in row['stats']:
            if stat['ignore_rate'] is not None:
                stat['ignore_rate'] = float(stat['ignore_rate'])
    for row in go['policy']:
        if row['suggestion']:
            row['suggestion']['ignore_rate'] = float(row['suggestion']['ignore_rate'])
    for reader in ('board', 'personal', 'calendar'):
        key = 'due_' + reader
        answers = ark[key] if reader == 'calendar' else go[key]
        if reader != 'calendar':
            for request, answer in checked_pairs(resolved, answers):
                assert ('zone' not in answer) == (request['zone'] == 'Local')
                answer.setdefault('zone', '')  # Go omits an empty label.
        result[key] = checked_pairs([dict(request, reader=reader) for request in resolved], answers)
    json.dump(result, sys.stdout, separators=(',', ':'), allow_nan=False)


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(prefix='due-decay-scroll-') as folder:
        main(Path(folder).resolve())
