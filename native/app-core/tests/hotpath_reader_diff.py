"""Compare trusted local release builds, including their actual C11 callers. No input logging."""
import argparse
from collections import Counter
from io import BytesIO
import json
from pathlib import Path
import random
import runpy
import struct
import subprocess

sources = runpy.run_path(str(Path(__file__).with_name('hotpath_readers.py')))
encode = sources['encode']
SEED = 53046


def generated(suites):
    rng = random.Random(SEED)
    choice = rng.choice
    texts = ['', ' \t', 'Café 🦀', '\ufeffname\u0085', 'Line\r\nnext', 'a\0b', '&<x> ```', 'check?']
    for i in range(4096):
        target = dict(machine_id='m', session_id=f's{i}')
        if i % 3 == 0:
            body = dict(target, archived=False, status='offline', capabilities={'read': True, 'send': False},
                        title=choice(texts), pending_switch={'to': 'x'}, transcript_path=choice(texts))
            body[choice(['archived', 'assistant', 'deleted', 'machine_id', 'status'])] = choice([False, True, None, 'm'])
            yield 'session_info', dict(operation='detail', input=dict(target=target, lookup=True, body=body))
        elif i % 3 == 1:
            code = choice(['conversation_deleted', 'session_hidden', 'not_found', None, 'next'])
            yield 'session_info', dict(operation='errors', input=dict(target=target, status=choice([404, 405, 410, 500]),
                                                                      body=json.dumps(dict(code=code))))
        else:
            yield 'session_info', dict(operation='server', input=dict(target=target, owner='owner', listed=False,
                                       raw_body=dict(target, title=choice(texts), transcript_path=f'/tmp/{i}.jsonl')))
        copies = suites['provider_import_link']
        if i % 2:
            text = choice(copies['links'])['input']['input']['text']
            yield 'provider_import_link', dict(operation='links', input=dict(text=text + choice(['', ' ', '%', '&v=2'])))
        else:
            p = copies['encode'][0]['input']['input']['provider']
            models = [dict(id=choice([str(j), 'same', choice(texts)]), name=choice(texts)) for j in range(i % 17)]
            yield 'provider_import_link', dict(operation='encode', input=dict(provider=dict(p, models=models)))
        if i % 4:
            options = [dict(source=choice(texts), source_label=choice(texts), name=choice([None, 2, choice(texts)]))
                       for _ in range(i % 16)] + [None, 1, [], {}, 'x']
            yield 'inbox_sources', dict(operation='options', input=dict(source_options=options))
        else:
            flags = {f's{j}': rng.choice((False, True)) for j in range(12)}
            yield 'inbox_sources', dict(operation='presence', input=dict(offers=flags, stored_sources={'s1': False}))
        prose = choice(['Ready. ', 'Visit `a.b?` ', '**Review**\n', '> skip\n', '~~~\ntext\n~~~', ''])
        row = dict(status=choice(['done', 'idle', 'working', 'interrupted']), last_text=prose + choice(texts),
                   bot=choice([None, {}, {'name': 'Help'}]), updated_at='2026-01-01T12:00:00Z',
                   archived=not i % 7, asks_read=not i % 9, pending_interactions=i % 3)
        yield 'bot_sessions', dict(row=row, seen_at=choice(['', '2026-01-01T11:59:58Z']))
        tray = sources['cards'](rng.randrange(2, 14))
        rng.shuffle(tray['interactions'])
        for c in tray['interactions']:
            c['kind'] = choice(['question', 'permission', 'future'])
            c['delegate'] = {choice(['what', 'cost', 'reason', 'why_now', 'recommend', 'deadline']): choice(texts)}
            c['answer_delivery'] = choice(['', 'queued', 'future', None])
        if i % 2:
            del tray['mutes']
        yield 'passed_up_cards', tray
        doc = suites['chat_export']['cases'][0]['input']
        items = list(sources['work'](1 + i % 3, choice(texts) + ('🦀' * (3998 + i % 5) if i % 8 == 0 else '')))
        items[1]['tool_input'] = {'command': choice(texts), '2': i, '1': [choice(texts), True]}
        items[2]['withdrawn'] = i % 7 == 0
        items[0]['text'] = choice(texts)
        rng.shuffle(items)
        yield 'chat_export', dict(doc, work=bool(i % 3), partial=bool(i % 2), items=items)
        if i % 5 == 0:
            yield 'due_groups', dict(operation='wait', now_ms=rng.randrange(-1000, 1000), tried=i % 6,
                                     boundary_ms=choice([None, 0, 21600000, 2**63 - 1, -2**63]))
        else:
            request = sources['dates'](i % 22)
            rng.shuffle(request['items'])
            yield 'due_groups', dict(request, reader=choice(['personal', 'board', 'calendar']))
        if i % 2:
            policy = choice(suites['attention_decay']['policy'])['input']['policy']
            stats = [dict(s, ignore_rate=choice([None, 0.7999999999999999, 0.8, 1.0])) for s in policy['stats']]
            yield 'attention_decay', dict(policy=dict(policy, stats=stats))
        else:
            history = sources['history'](rng.randrange(0, 49))
            rng.shuffle(history['stats']['events'])
            yield 'attention_decay', history
        bits = [rng.getrandbits(32) for _ in range(2)]
        raw = struct.pack('>5B3sII', 200, 1, i % 2, choice([0, 1, 2, 4, 8]), i % 4, rng.randbytes(3), *bits)
        if i % 3 or any((b >> 23) & 255 == 255 for b in bits):
            yield 'screen_input', dict(operation='decode', hex=choice([raw.hex(), raw.hex().upper()]))
        else:
            dy, dx = struct.unpack('>ff', raw[8:])
            yield 'screen_input', dict(operation='encode', kind=raw[2], phase=raw[3], momentum=raw[4], dy=dy, dx=dx)


def mutations(suites):
    for name, groups in suites.items():
        for rows in groups.values():
            for row in rows:
                item = row['input']
                yield name, encode(dict(reversed(list(item.items()))))
                yield name, json.dumps(item, ensure_ascii=True).encode()
                for key in item:
                    yield name, encode(dict(item, **{key: None}))
                    yield name, encode({k: v for k, v in item.items() if k != key})
                    yield name, encode({key: item[key]})[:-1] + b',' + encode(item)[1:]
        for raw in [b'null', b'[]', b'{', b'{}', b'{"input":[]}', b'{"operation":{}}']:
            yield name, raw
    for name in ['bot_sessions', 'passed_up_cards', 'chat_export', 'screen_input', 'due_groups']:
        data = encode(next(iter(suites[name].values()))[0]['input'])
        for i in range(0, len(data), max(len(data) // 32, 1)):
            yield name, data[:i] + b'!' + data[i + 1:]
    for i in range(16):
        for byte in range(256):
            data = bytearray.fromhex('c801010200ff00ff8000000000000001')
            data[i] = byte
            yield 'screen_input', encode(dict(operation='decode', hex=data.hex()))


def rust(exe, rows):
    def frame(name, raw):
        data = b'\x0c{"kind":"' + name.encode() + b'","input":' + raw + b'}'
        return struct.pack('<I', len(data)) + data

    out = BytesIO(subprocess.check_output([exe], input=b''.join(frame(*r) for r in rows)))
    for name, _ in rows:
        size, = struct.unpack('<I', out.read(4))
        record = out.read(size)
        if len(record) != size or record[0] not in (1, 2) or (record[0] == 2 and b'panicked' in record):
            raise AssertionError(f'{name}: invalid Rust reply')
        yield record
    assert out.read() == b'\x01\x00\x00\x00\x06'


def c11(exe, rows):
    data = b''.join(name.encode() + b'.check\t' + raw + b'\n' for name, raw in rows)
    out = BytesIO(subprocess.check_output([exe, '--replay'], input=data))
    for _ in rows:
        n = int(out.readline())
        data = out.read(n)
        assert len(data) == n
        yield data
    assert not out.read()


def check_load(name, result):
    # A nonempty result alone can be a diagnostic, or take an unintended short path.
    if name == 'session_info.wide':
        assert result['outcome'] == 'found_unlisted' and 'pending_switch' not in result['row']
    elif name == 'provider_import_link.fit256':
        assert result['fit'] == 'ids' and len(result['payload']['endpoints'][0]['models']) == 256
    elif name == 'inbox_sources.options512':
        assert len(result) == 256
    elif name == 'passed_up_cards.matrix':
        assert result['main'][0] == 'card-511' and len(result['lead']) == 2
    elif name == 'chat_export.work128':
        assert result.count('<details>') == 128
    elif name == 'due_groups.items512':
        assert result['next_boundary'] == '2026-03-08T12:00:00.000000001-04:00'
    elif name == 'attention_decay.events2048':
        assert result['writes'] == 2048 and result['pruned'] == 410
    elif name.startswith('screen_input.decode'):
        assert result['phase'] == 2


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('release', type=Path, nargs=2, help='two release directories, baseline first')
    before, after = map(Path.resolve, parser.parse_args().release)
    for file in ['libpersona_core.so', 'examples/host_replay']:
        if (before / file).read_bytes() == (after / file).read_bytes():
            parser.error(f'{file}: expected distinct builds')
    for base in [before, after]:
        linked = subprocess.check_output(['ldd', base / 'c11-time'], text=True)
        if f'libpersona_core.so => {base}/libpersona_core.so ' not in linked:
            parser.error('unexpected C library path')
    suites = sources['fixtures']()
    batches = [(name, req) for name, batch in sources['batches'](suites) for req in batch]
    batch_names = iter(name for name, _ in batches)
    for section, requests in [('fixtures', ((d, r['input']) for d, groups in suites.items()
                                             for rows in groups.values() for r in rows)),
                              ('batches', ((name.split('.')[0], req) for name, req in batches)),
                              ('generated', generated(suites)),
                              ('mutations', mutations(suites))]:
        counts, rejected = Counter(), Counter()
        expected = (r['expected'] for groups in suites.values() for rows in groups.values() for r in rows)
        rows = [(d, v if isinstance(v, bytes) else encode(v)) for d, v in requests]
        for offset in range(0, len(rows), 1024):
            block = rows[offset:offset + 1024]
            runs = [run(base / file, block) for run, file in [(rust, 'examples/host_replay'), (c11, 'c11-time')]
                    for base in [before, after]]
            for (name, _), a, b, x, y in zip(block, *runs, strict=True):
                counts[name] += 1
                if a != b or x != y or x != (a[1:] if a[0] == 1 else b''):
                    raise AssertionError(f'{section}/{name} #{counts[name]}: byte difference')
                if not x:
                    rejected[name] += 1
                if section == 'batches':
                    check_load(next(batch_names), json.loads(x))
                if section == 'fixtures' and json.loads(x) != next(expected):
                    raise AssertionError(f'{name} #{counts[name]}: fixture mismatch')
        if section != 'mutations' and rejected:
            raise AssertionError(f'{section}: unexpected refusals: {rejected}')
        if section == 'generated':
            assert counts == dict.fromkeys(sources['COUNTS'], 4096)
        print(section, sum(counts.values()), 'rejected', sum(rejected.values()), 'differences 0', dict(counts))


if __name__ == '__main__':
    main()
