"""Check trusted release hosts and independently linked C callers without logging inputs or answers."""
import argparse
from collections import Counter
from itertools import islice
import json
import math
from pathlib import Path
import random
import runpy
import struct
import subprocess

HERE = Path(__file__).resolve().parent
src = runpy.run_path(str(HERE / 'hotpath_projections.py'))
clients = runpy.run_path(str(HERE / 'hotpath_reader_diff.py'))
decisions = runpy.run_path(str(HERE / 'hotpath_decision_diff.py'))
handoffs = runpy.run_path(str(HERE / 'hotpath_handoff_diff.py'))
encode = src['encode']
SEED = 53223
FRAMES = ('screen_link', 'screen_video')


def generated(suites):
    rng = random.Random(SEED)
    pick = rng.choice
    texts = ['', '\t ', '🦀\n\n> ', 'a\0b', 'Café', 'z\u2028x', '\ufeff\u0085', '```\n````', '\r\n > ']
    for i in range(4096):
        fields = list(pick(suites['approval_policy'])['input'].items())
        rng.shuffle(fields)
        yield 'approval_policy', encode(dict(fields)).replace(b'_', b'\\u005f' if i % 2 else b'_')
        payload = rng.randbytes(rng.randrange(257))
        offset = rng.getrandbits(64)
        if i % 2:
            yield 'screen_link', src['wire'](1, struct.pack('>BQ', i % 256, offset) + payload)
            yield 'screen_video', dict(encode=dict(type='frame', number=i, capture_micros=offset,
                                                   flags=i % 256, sample_hex=payload.hex().upper()))
        else:
            yield 'screen_link', dict(encode=dict(type='data', channel=i % 256, offset=offset,
                                                  bytes_hex=payload.hex().upper()))
            yield 'screen_video', src['wire'](3, struct.pack('>IQB', i, offset, i % 256) + payload)
        if i % 3:
            request = src['settle'](rng.randrange(2, 32))
            rng.shuffle(request['events'])
            for event in request['events']:
                event.update(handed=bool(rng.randrange(2)), role=pick(['manager', 'other']),
                             manager=pick(['owner', 'owner', pick(texts)]), delivered=pick(['yes', 'none', 'next']))
            yield 'todo_writes', dict(operation='settle', input=request)
        else:
            outcome = src['write'](rng.randrange(65536))
            if i % 2:
                outcome['op_id'] = outcome['op_id'].upper()
            yield 'todo_writes', dict(operation='outcome', input=outcome)
        if i % 2:
            data = src['draft'](i % 11)
            rng.shuffle(data['comments'])
            for comment in data['comments']:
                comment.update(quoted=pick(texts), note=pick(texts) + ('é🦀' * 1334 if i % 64 == 1 else ''))
                if 'code' in comment:
                    comment['code'].update(file=pick(texts), diff=pick(['staged', 'since 3ab', 'turn ..live', 'next']))
                if 'element' in comment:
                    comment['element'].update(component=pick(texts), source=pick(texts), text=pick(texts))
            yield 'comments', dict(operation='write', input=data)
        else:
            doc = src['document'](i % 9)['message']
            doc = doc.replace('```', pick(['```', '````', '``', '```\r'])).replace('> ', pick(['>', ' > ', '   > ']))
            yield 'comments', dict(operation='read', input=dict(message=pick(texts) + doc + pick(texts)))
        if i % 3 == 0:
            base = pick(suites['map_tiles'][:9])['input']['input']
            config = dict(base['config'] or {}, min_zoom=rng.randrange(-1, 24), attribution=pick(texts))
            yield 'map_tiles', dict(operation='descriptor', input=dict(base, config=config))
        elif i % 3 == 1:
            base = dict(tiles='/api/t/{x}/{y}/{z}' + pick(texts), coords=pick(['', 'gcj02', 'wgs84', None, 'other']),
                        min_zoom=pick([0, 2.5, -1, None]), max_zoom=pick([1, 22, 23, 1.0000000000000002]),
                        attribution=pick(texts))
            yield 'map_tiles', dict(operation='read_base', input=dict(map_tiles=base))
        else:
            yield 'map_tiles', dict(operation=pick(['gcj02', 'from_gcj02', 'is_shifted']),
                                    input=dict(lat=rng.uniform(15, 58), lon=rng.uniform(71, 138)))
        size = lambda: [rng.randrange(-5, 4096), rng.randrange(-5, 4096)]
        yield 'screen_tier_ladder', dict(src['ladder'](i), pixels=size(), points=size(), maxFps=rng.randrange(-1, 80))
        steps = src['signals'](i % 17)['steps']
        steps.append(dict(pathChanged={}))
        for step in steps:
            if 'frame' in step:
                step['frame'].update(firstByte=pick([None, 0, 900000]), bytes=pick([31999, 32000, 2**32 - 1]),
                                     refinement=i % 7 == 0, fps=pick([-1, 15, 60]))
            elif 'take' in step:
                step['take']['now'] = pick([0, 500000, 2000000, 2100001, 2**64 - 1])
        rng.shuffle(steps)
        steps.append(dict(take=dict(now=rng.randrange(2000000))))
        yield 'screen_tier_signals', dict(steps=steps)
        trace = src['policy'](rng.randrange(2, 25))
        trace['init'].update(remembered=pick([-1, 1, 99, None]), maxScale=pick([0.5, 1.0, None]))
        trace['steps'].extend(src['policy'](4, rebuild=True)['steps'])
        for step in trace['steps']:
            if 'tick' in step:
                step['tick']['signals'].update(queueP50Ms=pick([None, 150, 400, 401]), queueP95Ms=pick([49, 50]),
                                               burstKbps=[rng.randrange(50000) for _ in range(i % 7)])
        rng.shuffle(trace['steps'])
        yield 'screen_tier_policy', trace
    yield from decisions['generated'](src['decisions'], suites)
    yield from handoffs['generated'](src['handoffs'])


def mutations(suites):
    yield from decisions['mutations'](src['decisions'], suites, encode)
    yield from handoffs['mutations'](src['handoffs'], suites, encode)
    for name, rows in suites.items():
        for row in rows:
            item = row['input']
            yield name, json.dumps(item, ensure_ascii=True).encode()
            yield name, dict(reversed(list(item.items())))
            for key in item:
                yield name, dict(item, **{key: None})
                yield name, {k: v for k, v in item.items() if k != key}
                yield name, encode({key: item[key]})[:-1] + b',' + encode(item)[1:]
            if name in FRAMES:
                hex_field = item['frame_hex']
                for end in range(len(hex_field)):
                    yield name, dict(frame_hex=hex_field[:end])
                yield name, dict(frame_hex=hex_field.upper())
                yield name, dict(frame_hex=hex_field[:-1] + 'g')
                message = src['reverse_frame'](name, row)['encode']
                yield name, dict(encode=dict(message, extra=0))
                yield name, b'{"encode":{"type":"data",' + encode(message)[1:] + b'}'
        for invalid in [b'{', b'[]', b'null', b'{}', b'{"steps":[]}', b'{"operation":{}}']:
            yield name, invalid
    for name, length in [('screen_link', 14), ('screen_video', 18)]:
        header = bytearray.fromhex(('0000000a01' if length == 14 else '0000000e03') + 'ff' * (length - 5))
        for j in range(length):
            for b in range(256):
                value = header.copy()
                value[j] = b
                yield name, dict(frame_hex=value.hex())
        for size in (0, 1, 2, 7, 8, 9, 63, 64, 65, 65535, 65536):
            data = 'ff' * size
            if name == 'screen_video':
                yield name, dict(encode=dict(type='format', parameter_sets_hex=['', data]))
            yield name, dict(encode=dict(type='unknown', code=200, body_hex=data))
    for n in range(258):
        yield 'screen_link', dict(encode=dict(type='resumed', entries=[[1 + i % 255, i] for i in range(n)]))
        yield 'screen_video', dict(encode=dict(type='format', parameter_sets_hex=['aB'] * n))
    for spelling in ('0', '-0', '1.0000000000000002', '9.90e+1', '1e400', 'null', '"0"'):
        yield 'screen_video', ('{"encode":{"type":"update","scale":' + spelling + '}}').encode()
        yield 'map_tiles', ('{"operation":"read_base","input":{"map_tiles":{"tiles":0,"tiles":"/api/{x}/{y}/{z}",'
                            '"min_zoom":' + spelling + '}}}').encode()
        yield 'screen_tier_policy', encode(src['policy'](5)).replace(b'20000,18000', b'1,' + spelling.encode())
    for fields in [b'"tiles":"/api/{x}/{y}/{z}","coords":"gcj02","coords":false',
                   b'"tiles":0,"tiles":"/api/{x}/{y}/{z}","attribution":"\\u0041"',
                   b'"tiles":"/api/{x}/{y}/{z}","min_zoom":22,"min_zoom":0,"extra":[{},1e400]',
                   b'"tiles":"/api/{x}/{y}/{z}","coords":"wgs84","attribution":"\\uD800"']:
        yield 'map_tiles', b'{"operation":"read_base","input":{"map_tiles":{' + fields + b'}}}'
    for name, code in [('screen_link', 4), ('screen_video', 5)]:
        key = 'token' if name == 'screen_link' else 'reason'
        for extra in ('', ',"x":{}', ',"x":1,"x":2', ',"type":null', ',"x":[1e400]'):
            yield name, src['wire'](code, ('{"' + key + '":"a"' + extra + '}').encode())
        for field in ('frame_hex', 'encode'):
            yield name, ('{"' + field + '":"\\u0030g"}').encode()
    for n in (0, 1, 3998, 3999, 4000, 4001):
        for suffix in ('', '🦀', '\n > text', '\ufeff'):
            item = dict(quoted='\n' + suffix, note='a' * n + suffix)
            yield 'comments', dict(operation='write', input=dict(comments=[item, item], text=' '))
    for index in range(20):
        request = src['settle'](20)
        request['events'][index]['extra'] = True
        yield 'todo_writes', dict(operation='settle', input=request)
    for edge in (250000, 500000, 750000, 1000000, 2000000, 10000000):
        for delta in (-1, 0, 1):
            steps = src['signals'](9)['steps']
            for now in (edge + delta + 100000, 0, 2**64 - 1):
                steps.append(dict(take=dict(now=now)))
            yield 'screen_tier_signals', dict(steps=steps)


def matches(got, want, epsilon):
    if isinstance(want, dict):
        return (isinstance(got, dict) and got.keys() == want.keys() and
                all(matches(got[k], v, epsilon) for k, v in want.items()))
    if isinstance(want, list):
        return (isinstance(got, list) and len(got) == len(want) and
                all(matches(x, y, epsilon) for x, y in zip(got, want)))
    if type(want) in (int, float):
        return type(got) in (int, float) and abs(got - want) <= epsilon
    return type(got) is type(want) and got == want


def check_fixture(name, row, got):
    # Only the independent fixture answers use their published tolerances. Versions compare as bytes.
    epsilon = 1e-6 if name.startswith('screen_tier_') else 1e-8 if row['input'].get('operation') == 'gcj02' else 0
    if name == 'speakers_align':
        epsilon = 1e-9  # Same independent decimal answers as snapshot_replay.rs, not an A/B tolerance.
    assert matches(got, row['expected'], epsilon), name


def check_reverse(name, row, got):
    if row['exact']:
        assert got == row['input']
        return
    frame = bytes.fromhex(got['frame_hex'])
    assert int.from_bytes(frame[:4], 'big') == len(frame) - 4
    assert frame[4] == bytes.fromhex(row['input']['frame_hex'])[4]
    body = json.loads(frame[5:])
    expected = row['expected'].copy()
    kind = expected.pop('type')
    assert matches(body, expected['paths'] if kind == 'paths' else expected, 0), name


def check_load(batch, got):
    if batch.endswith('.read64k'):
        assert len(got.get('sample_hex', got.get('bytes_hex'))) == 2 * 65536
    elif batch.endswith('.write64k'):
        assert len(got['frame_hex']) == 2 * (65536 + (14 if batch.startswith('screen_link.') else 18))
    elif batch == 'todo_writes.settle1024':
        assert got['settled_at'] == 1022 and got['state'] == 'failed'
    elif batch == 'comments.read256':
        assert len(got['comments']) == 256 and got['comments'][0]['note'] == 'Note 255' and got['rest'] == 'Summary'
    elif batch == 'comments.write256':
        assert '> Code comment 256\n' in got['message'] and got['message'].endswith('Note 0\n> > keep\n\nSummary')
    elif batch == 'map_tiles.grid512':
        assert got.keys() == {'lat', 'lon'} and all(map(math.isfinite, got.values()))
    elif batch == 'screen_tier_signals.burst512':
        assert len(got[0]['burstKbps']) == 512
    elif batch == 'screen_tier_signals.windows480':
        assert len(got) == 61 and sum(len(s['burstKbps']) for s in got) == 480
    elif batch == 'screen_tier_policy.steps512':
        assert len(got['changes']) == 448 and any(got['changes']) and None in got['changes']
    elif batch == 'screen_tier_policy.rebuild512':
        assert len(got['changes']) == 512 and all(got['changes'])
    elif batch.partition('.')[0] in src['handoffs']['COUNTS']:
        handoffs['check_load'](batch, got)
    else:
        decisions['check_load'](batch, got)


def compare(builds, section, requests):
    counts, errors = Counter(), Counter()
    it = iter(requests)
    while block := list(islice(it, 512)):
        rows = [(name, v if isinstance(v, bytes) else encode(v)) for name, v, _ in block]
        assert all(b'\n' not in raw for _, raw in rows)
        runs = [clients[run](base / filename, rows) for base in builds
                for run, filename in [('rust', 'examples/host_replay'), ('c11', 'projections-time')]]
        for (name, _, check), *records in zip(block, *runs, strict=True):
            counts[name] += 1
            rust, c = records[:2]
            if records != [rust, c] * len(builds) or c != (rust[1:] if rust[0] == 1 else b''):
                raise AssertionError(f'{section}/{name} #{counts[name]}: byte difference')
            if rust[0] == 2:
                errors[name] += 1
            elif section == 'fixtures':
                check_fixture(name, check, json.loads(c))
            elif section == 'reverse':
                check_reverse(name, check, json.loads(c))
            elif section == 'batches':
                check_load(check, json.loads(c))
    if section == 'mutations':
        assert set(errors) == set(src['COUNTS'])
    else:
        assert not errors, (section, errors)
    if section == 'generated':
        assert counts == dict.fromkeys(src['COUNTS'], 4096)
    if section == 'references':
        assert set(counts) == set(src['handoffs']['COUNTS'])
    print(section, sum(counts.values()), 'rejected', sum(errors.values()), 'differences 0', dict(counts))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('before', type=Path)
    parser.add_argument('after', type=Path, nargs='?', help='omit for single-build preflight only')
    parser.add_argument('--references', action='store_true',
                        help='also replay both Go/Web differentials (Linux, Node 24, locked Web and Go dependencies)')
    args = parser.parse_args()
    builds = [path.resolve() for path in [args.before, args.after] if path]
    if len(builds) == 1:
        print('Single-build preflight only; no A/B comparison')
    else:
        for filename in ['libpersona_core.so', 'examples/host_replay']:
            if (builds[0] / filename).read_bytes() == (builds[1] / filename).read_bytes():
                parser.error(f'{filename}: expected distinct builds')
    for base in builds:
        for mode in ['time', 'count']:
            linked = subprocess.check_output(['ldd', base / ('projections-' + mode)], text=True)
            if f'libpersona_core.so => {base}/libpersona_core.so ' not in linked:
                parser.error('unexpected C library path')
    suites = src['fixtures']()
    compare(builds, 'fixtures', ((d, row['input'], row) for d, rows in suites.items() for row in rows))
    compare(builds, 'reverse', ((d, src['reverse_frame'](d, row), row) for d in FRAMES for row in suites[d]))
    compare(builds, 'batches', ((batch.split('.')[0], item, batch) for batch, rows in src['batches'](suites)
                                for item in rows))
    for generate in (generated, mutations):
        compare(builds, generate.__name__, ((d, item, None) for d, item in generate(suites)))
    if args.references:
        compare(builds, 'references', handoffs['references'](builds[-1] / 'examples/host_replay'))


if __name__ == '__main__':
    main()
