"""One deterministic stream of projection requests for all four host builds (#53223)."""
import json
import math
from pathlib import Path
import runpy
import struct
import sys

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parents[2] / 'spec/fixtures'
decisions = runpy.run_path(str(HERE / 'hotpath_decisions.py'))
handoffs = runpy.run_path(str(HERE / 'hotpath_handoffs.py'))
COUNTS = dict(approval_policy=80, screen_link=17, screen_video=20, todo_writes=27, comments=14,
              map_tiles=20, screen_tier_ladder=13, screen_tier_signals=14, screen_tier_policy=29,
              **decisions['COUNTS'], **handoffs['COUNTS'])


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'), allow_nan=False).encode()


def fixtures():
    manifest = json.loads((HERE / 'approval_screen_manifest.json').read_bytes())

    def cases(key, path):
        rows = json.loads((FIXTURES / path).read_bytes())['cases']
        assert [r['name'] for r in rows] == manifest[key]
        return rows

    suites = {'approval_policy': cases('ios_current', 'approval/ios_current.json') +
              cases('unified', 'approval/unified.json')}
    for name in ('screen_link', 'screen_video'):
        suites[name] = cases(name, name.replace('_', '-') + '/messages.json')
    groups = runpy.run_path(str(HERE / 'todo_comments_map_cases.py'))['expand']()['cases']
    suites.update(todo_writes=groups['outcome'] + groups['settle'], comments=groups['write'] + groups['read'],
                  map_tiles=groups['descriptor'] + groups['gcj02'])
    tiers = json.loads((HERE / 'screen_tiers_manifest.json').read_bytes())
    for kind in ('ladder', 'signals', 'policy'):
        root = FIXTURES / 'screen-tiers' / kind
        assert sorted(f.stem for f in root.glob('*.json')) == tiers[kind]
        rows = []
        for name in tiers[kind]:
            case = json.loads((root / (name + '.json')).read_bytes())
            assert case['name'] == name
            if kind == 'ladder':
                rows.append(case)
                continue
            steps, answers = case['steps'], []
            for step in steps:
                responds = 'take' in step if kind == 'signals' else 'helper' not in step
                assert ('expected' in step) == responds
                if responds:
                    answers.append(step.pop('expected'))
                assert len(step) == 1
            if kind == 'signals':
                rows.append(dict(input=dict(steps=steps), expected=answers))
            else:
                rows.append(dict(input=dict(init=case['init'], steps=steps),
                                 expected=dict(start=case['start'], changes=answers)))
        suites['screen_tier_' + kind] = rows
    suites.update(decisions['fixtures'](FIXTURES))
    suites.update(handoffs['fixtures'](FIXTURES))
    assert {name: len(rows) for name, rows in suites.items()} == COUNTS
    return suites


def reverse_frame(domain, row):
    message = row['expected'].copy()
    if domain == 'screen_link' and message['type'] == 'unknown':
        message['body_hex'] = row['input']['frame_hex'][10:]
    return dict(encode=message)


def wire(code, body):
    return dict(frame_hex=(struct.pack('>IB', len(body) + 1, code) + body).hex())


def write(i):
    return dict(route=('answer', 'message')[i % 2], op_id=f'abcdef00-0000-4000-8000-{i:012x}',
                status=(0, 200, 202, 404, 409, 503)[i % 6], delivered=('pending', 'yes', 'unknown', 'none')[i % 4],
                code=('assistant_offline', 'answer_recorded', 'next', 'tasks_contracts_unavailable', None)[i % 5])


def settle(n):
    events = [dict(role='manager', manager='owner', ref=f'r{i % 5}', delivered='yes') for i in range(n)]
    events[-2:] = [dict(role='manager', manager='owner', ref='round', delivered=d) for d in ('none', 'yes')]
    return dict(write=dict(write(0), status=200, code=None), todo_id='t', manager='owner',
                delivery_ref='round', events=events)


def draft(n):
    comments = []
    for i in reversed(range(n)):
        comment = dict(note=f'Note {i}\n> keep', quoted='One\n```\nTwo 🦀')
        if i % 3 == 0:
            comment['code'] = {'file': 'src/lib.rs', 'from': i + 1, 'to': i + 4, 'diff': 'commit abcdef123',
                               'lang': 'rs', 'omitted': i, 'old': i % 2 == 0}
        if i % 3 == 1:
            comment['element'] = dict(url='https://example.com/', selector=f'#item-{i}', component='Row',
                                      source='view:4', text='One\t \ntwo')
        comments.append(comment)
    return dict(comments=comments, text='Summary')


def document(n):
    blocks = []
    for i in reversed(range(n)):
        title = [f'Comment {i}\n> Selected text:\n> > A\n> > B',
                 f'Code comment {i}\n> File: file.rs:{i + 1}\n> Diff: staged\n> ```rs\n> a\n> ```',
                 f'Element comment {i}\n> Page: /\n> Element: #item-{i}\n> ```html\n> b\n> ```'][i % 3]
        blocks.append(f'> {title}\n> \n> Note {i}')
    return dict(message='\n\n'.join([*blocks, 'Summary']))


def viewport():
    # The public boundary transforms one point at a time. Build tile centers outside the timer.
    for z in (5, 10, 15, 20):
        size = 1 << z
        x = int((116 / 360 + 0.5) * size)
        y = int((1 - math.asinh(math.tan(math.radians(40))) / math.pi) * size / 2)
        for row in range(y - 4, y + 4):
            lat = math.degrees(math.atan(math.sinh(math.pi * (1 - (2 * row + 1) / size))))
            for col in range(x - 8, x + 8):
                lon = ((col % size + 0.5) / size - 0.5) * 360
                yield dict(operation='gcj02' if col % 2 else 'from_gcj02', input=dict(lat=lat, lon=lon))


def ladder(i):
    return dict(points=[1512, 982], pixels=[3024, 1964], maxSize=(0, 1001, 2868, 4096)[i % 4],
                bias=('auto', 'smoother', 'sharper')[i % 3], maxFps=(15, 30, 45, 60)[i // 4 % 4],
                capKbps=(199, 200, 5000, 12000, 0)[i % 5], codec=('HEVC', 'H264')[i % 2])


def signals(n, burst=False):
    steps = []
    for i in range(n):
        at = 100_000 + 16_667 * i
        steps.append(dict(frame=dict(capture=at - 5000 * (i % 21), arrival=at, firstByte=at - 5000,
                                     bytes=32000 + i, refinement=burst, keyframe=i % 60 == 0, fps=60)))
        if not burst:
            steps.extend([dict(decoded=dict(ms=0.25 * (i % 32), at=at)),
                          dict(shown=dict(replaced=i % 9 == 0, at=at))])
            if i % 8 == 7:
                steps.append(dict(take=dict(now=at)))
    steps.append(dict(take=dict(now=16_667 * n + 100_000)))
    return dict(steps=steps)


def policy(n, rebuild=False):
    init = dict(display=dict(points=[1512, 982], pixels=[3024, 1964], maxSize=2868), bias='auto',
                capKbps=12000, maxFps=60, link=dict(kind='relay', via='cellular'), now=0)
    steps = []
    for i in range(n):
        now = i / 4
        if rebuild:
            if i % 2:
                steps.append(dict(setBudget=dict(now=now, capKbps=12000, maxFps=30 if i % 4 == 1 else 60)))
            else:
                steps.append(dict(setBias=dict(now=now, bias='auto' if i % 4 else 'smoother')))
        elif i % 64 == 0:
            steps.append(dict(path=dict(now=now, to=dict(kind='relay', via='cellular'))))
        elif i % 8 == 1:
            steps.append(dict(helper=dict(kbps=12000, targetKbps=12000, skipped=0)))
        else:
            queue = 420 if i % 64 > 59 else 8
            sample = dict(frames=15, queueP50Ms=queue, queueP95Ms=queue, queueLastMs=queue, queueRising=False,
                          queueFalling=False, deliveredKbps=None, burstKbps=[20000, 18000, 16000],
                          lateShare=None, decodeP95Ms=4.5, replacedShare=0)
            steps.append(dict(tick=dict(signals=sample, now=now)))
    return dict(init=init, steps=steps)


def batches(suites):
    def inputs(name, operation=None):
        return [r['input'] for r in suites[name] if not operation or r['input']['operation'] == operation]

    cells = inputs('approval_policy')
    yield 'approval_policy.matrix', cells
    yield 'approval_policy.commands256', [cells[(i * 31) % len(cells)] for i in range(256)]
    yield 'approval_policy.locked', [c for c in cells if c['locked'] and c['entry'] != 'conversation']
    payload = bytes(range(256)) * 256
    for domain in ('screen_link', 'screen_video'):
        yield domain + '.decode', inputs(domain)
        yield domain + '.encode', [reverse_frame(domain, row) for row in suites[domain]]
        if domain == 'screen_link':
            yield domain + '.stream256', [wire(1, struct.pack('>BQ', 1 + i % 3, i * 128) + payload[:128])
                                          for i in range(256)]
            yield domain + '.write256', [dict(encode=dict(type='data', channel=1 + i % 3, offset=i * 128,
                                                           bytes_hex=payload[:128].hex())) for i in range(256)]
            yield domain + '.channels255', [dict(encode=dict(type='use', entries=[[i, 2**64 - i] for i in range(1, 256)]))]
            frame = wire(1, struct.pack('>BQ', 2, 2**64 - 1) + payload)
            message = dict(type='data', channel=2, offset=2**64 - 1, bytes_hex=payload.hex())
        else:
            yield domain + '.reports256', [wire(17, struct.pack('>IQQIB', i, i * 16000, i * 16000 + 500, 65536, i))
                                           for i in range(256)]
            yield domain + '.write256', [dict(encode=dict(type='report', last_frame=i, capture_micros=i * 16000,
                                                           arrival_micros=i * 16000 + 500, bytes_since_last=65536,
                                                           flags=i)) for i in range(256)]
            frame = wire(3, struct.pack('>IQB', 42, 2**64 - 1, 255) + payload)
            message = dict(type='frame', number=42, capture_micros=2**64 - 1, flags=255, sample_hex=payload.hex())
        yield domain + '.read64k', [frame]
        yield domain + '.write64k', [dict(encode=message)]
    yield 'todo_writes.replies', inputs('todo_writes')
    yield 'todo_writes.outcomes256', [dict(operation='outcome', input=write(i)) for i in range(256)]
    yield 'todo_writes.settle1024', [dict(operation='settle', input=settle(1024))]
    for op, build in [('read', document), ('write', draft)]:
        yield 'comments.' + op, inputs('comments', op)
        yield f'comments.{op}256', [dict(operation=op, input=build(256))]
    yield 'comments.clip', [dict(operation='write', input=dict(comments=[dict(quoted='a', note='x' * n + '🦀')], text=''))
                            for n in (3998, 3999, 4000)]
    yield 'map_tiles.descriptors', inputs('map_tiles', 'descriptor')
    yield 'map_tiles.bases', [dict(operation='read_base', input=dict(map_tiles=dict(
        tiles='/api/map/{z}/{x}/{y}', coords='gcj02', min_zoom=z // 2, max_zoom=z, attribution=' © '))) for z in range(23)]
    yield 'map_tiles.edges', inputs('map_tiles', 'gcj02')
    yield 'map_tiles.grid512', list(viewport())
    yield 'screen_tier_ladder.cases', inputs('screen_tier_ladder')
    yield 'screen_tier_ladder.caps256', [ladder(i) for i in range(256)]
    yield 'screen_tier_signals.cases', inputs('screen_tier_signals')
    yield 'screen_tier_signals.burst512', [signals(512, burst=True)]
    yield 'screen_tier_signals.windows480', [signals(480)]
    yield 'screen_tier_policy.cases', inputs('screen_tier_policy')
    yield 'screen_tier_policy.steps512', [policy(512)]
    yield 'screen_tier_policy.rebuild512', [policy(512, rebuild=True)]
    yield from decisions['batches'](suites)
    yield from handoffs['batches'](suites)


if __name__ == '__main__':
    for name, batch in batches(fixtures()):
        assert 0 < len(batch) <= 512
        for request in batch:
            sys.stdout.buffer.write(name.encode() + b'\t' + encode(request) + b'\n')
