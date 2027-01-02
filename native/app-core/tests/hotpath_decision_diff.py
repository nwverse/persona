"""Deterministic additions to hotpath_projection_diff.py for the six readers in #53352."""
import json
import math
from pathlib import Path
import random
import runpy

HERE = Path(__file__).resolve().parent
SEED = 53352


def generated(src, suites):
    rng = random.Random(SEED)
    pick = rng.choice
    texts = ['', '\t ', 'Cafe\u0301', 'ﬁßKſ', '🦀', 'x\x00y', '１2３', 'A\u209d\u0301', 'ｶﾞ', 'Ω', '界',
             'a\u2028b\u2029', 'a\\b', 'a"b', 'abacaba', 'ABCDE', 'check 123', '<a>&b']
    codes = [r['input'] for r in suites[src['PROBLEMS']]]
    for i in range(4096):
        text = ''.join(rng.choices(texts, k=i % 8))
        spans = []
        for _ in range(i % 11):
            t = rng.randrange(-4, 12) / 4
            spans.append(dict(start=t, end=t + pick([0, .5, 1, 2]), text=pick(texts + [text, text[:len(text) // 2]])))
        yield 'meeting_echo', src['echo'](text, spans, 1, pick([0, 1, 2, 2.5]))
        if i % 3:
            yield src['PROBLEMS'], {pick(['extension_code', 'problem']): text + str(i)}
        else:
            yield src['PROBLEMS'], pick(codes)
        fields = list(src['readiness'](rng.randrange(64)).items())
        rng.shuffle(fields)
        yield 'capability_matrix', json.dumps(dict(fields)).replace('_', '\\u005f' if i % 2 else '_').encode()
        n = rng.randrange(1, 40)
        op = ('pair', 'number', 'pair', 'trim', 'align', 'stats', 'quality')[i % 7]
        if op in ('pair', 'number'):
            request = src['pairing'](n, rng.randint(1, n))
            if op == 'number':
                request = dict(operation=op, input=dict(raw_turns=request['input']['raw_turns']))
            turns = request['input']['raw_turns']
        elif op == 'trim':
            turns = src['pairing'](n, 5)['input']['prev_turns']
            request = dict(operation=op, input=dict(length=rng.random() * 2 * n, turns=turns))
        else:
            request = src['timeline'](op, n)
            data = request['input']
            data.update(timing=pick(['exact', 'turn', 'spread']))
            for segment in data['segments']:
                segment.update(text=pick(texts), source=pick(['hub', 'device']), echo=rng.random() < .1)
                segment['end'] -= pick([0, 1, 2, 1e-9])
            rng.shuffle(data['segments'])
            turns = data['turns']
        for turn in turns:
            start = rng.randrange(n) * 2 + pick([0, .5, 1e-9])
            turn[:2] = [start, start + pick([1, 1.5, 2, 4, rng.random() + .1])]
        rng.shuffle(turns)
        yield 'speakers_align', request
        snapshot = src['inventory'](i % 32, pick([None, 'working', 'idle', 'needs_you']))
        for record in snapshot['records']:
            row = record['session']
            row.update(title=pick(texts), session_id=pick([row['session_id'], 'dup', pick(texts)]),
                       last_text=pick(texts) * (i % 85), awaits_reply=bool(rng.randrange(2)))
            record.update(pin_session=rng.randrange(5) == 0, hidden_by_directory=rng.randrange(5) == 0,
                          last_opened_at=pick([None, src['NOW'], '2026-11-30T11:59:59.999999999Z']),
                          open_ema=pick([None, -1, rng.random() * 20]))
        rng.shuffle(snapshot['records'])
        yield 'agent_highlights', snapshot
        push = src['decision'](i, pick(src['LINKS']) + pick(texts), pick(['', 'answer', 'open_only', 'new', None]))
        push['todo'].update(ask=text, recommend=pick(texts), options=rng.choices([None, *texts], k=i % 17))
        push['todo'] = {pick([k, k.upper()]): v for k, v in push['todo'].items()}
        yield 'todo_push', push


def mutations(src, suites, encode):
    # The host envelope strips external whitespace. Pad *inside* the object to test the same byte limit on C.
    for name in src['COUNTS']:
        raw = encode(suites[name][0]['input'])
        for size in (524287, 524288, 524289):
            yield name, raw[:-1] + b' ' * (size - len(raw)) + b'}'
        for i in range(0, len(raw), max(len(raw) // 32, 1)):
            yield name, raw[:i] + b'!' + raw[i + 1:]
    reference = runpy.run_path(str(HERE / 'alignment_highlights_push_differential.py'))
    for name, generator in [('speakers_align', 'intervals'), ('agent_highlights', 'inventories'),
                            ('todo_push', 'decisions')]:
        for item in reference[generator]():
            yield name, item
    for n in (1, 2, 29, 30, 31, 32, 63, 64, 65, 127, 128, 129, 512):
        for text in ('a' + '\u0301' * n, 'ab' * n, ''.join(chr(0x4e00 + i) for i in range(n))):
            for t in (math.nextafter(2.5, 0), 2.5, math.nextafter(2.5, math.inf)):
                yield 'meeting_echo', src['echo'](text, [dict(start=t, end=4, text=text[:n // 2] + 'A'),
                                                        dict(start=1, end=1, text=text[n // 2:])])
    for code in ('upstream_busy', 'no_upstream', 'next', 'upstream_failed', 'x' * 1024):
        for key in ('problem', 'extension_code'):
            yield src['PROBLEMS'], encode({key: code}).replace(b'_', b'\\u005f')
            yield src['PROBLEMS'], dict(problem=code, extension_code=code)
    for i in range(64):
        row = src['readiness'](i)
        for key in row:
            yield 'capability_matrix', dict(row, **{key: int(row[key])})
    for threshold in (0.5, 1, 7, 1 << 22):
        for t in (math.nextafter(threshold, 0), threshold, math.nextafter(threshold, math.inf)):
            yield 'speakers_align', dict(operation='pair', input=dict(
                raw_turns=[[0, threshold * 2, 'b'], [0, threshold * 2, 'a']],
                prev_turns=[[-0.0, t, 's10'], [0, threshold, 's2']]))
    for n in (2048, 2049):
        yield 'speakers_align', src['pairing'](n, n)  # at and above the work budget
    for n in (511, 512, 513):
        pairing = src['pairing'](n, n, dense=True)
        prev = pairing['input']['prev_turns'][:256]
        pairing['input']['prev_turns'] = prev
        yield 'speakers_align', pairing  # candidate cells
        yield 'speakers_align', dict(operation='align', input=dict(timing='turn', quality='ok', turns=prev,
                                      covered=[[0, 2]], segments=[dict(start=0, end=1, source='device')] * n))
    for n in (14, 15, 16, 24, 25, 26, 128):
        for state in ('working', 'needs_you', 'idle'):
            request = src['inventory'](n, state)
            for i, row in enumerate(request['records']):
                # Distinct identities can have the same concatenated sort key.
                row['session'].update(machine_id='\0' * i + 'm', session_id='s' + '\0' * (n - i), title=str(i))
            yield 'agent_highlights', request
    for i in range(256):
        for url in ('http://x:{0}:2/', 'https://example.org/%{0:02x}', 'https://example.org/#%{0:02x}',
                    'https://%{0:02x}@example.org/', 'https://example.org/?x=%{0:02x}'):
            yield 'todo_push', src['decision'](i, url.format(i))
    base = encode(src['decision'](0))[:-2]
    for field in ('LOCKSCREEN', 'lockſcreen', 'locKscreen', 'OPTIONS', 'ask', 'responses', 'extra'):
        for raw in [b'null', b'1e400', b'"\\ud800"', b'[null,false]', b'"answer"', b'{"a":1,"a":2}']:
            yield 'todo_push', base + b',' + encode(field) + b':' + raw + b'}}'


def check_load(batch, got):
    if batch in ('meeting_echo.recording2048', 'meeting_echo.dense128', 'meeting_echo.unicode64'):
        assert got == {'echo': True}
    elif batch.startswith('meeting_transcription_problems.'):
        assert isinstance(got['problem'], str) and 'kind' in got
    elif batch.startswith('capability_matrix.'):
        assert [v['id'] for v in got['capabilities']] == ['model', 'launcher', 'hub', 'push', 'channel']
    elif batch == 'speakers_align.number512':
        assert len(got['turns']) == 512 and got['next'] == 33
    elif batch in ('speakers_align.pair1024', 'speakers_align.sparse512', 'speakers_align.dense96'):
        n, tracks = {'pair1024': (1024, 64), 'sparse512': (512, 512), 'dense96': (96, 96)}[batch.split('.')[1]]
        assert got['next'] == tracks + 1 and len(got['people']) == tracks
        assert [t[2] for t in got['turns']] == [f's{i % tracks + 1}' for i in reversed(range(n))]
    elif batch == 'speakers_align.trim1024':
        assert len(got['turns']) == 512 and got['turns'][0][1] == 1023
    elif batch == 'speakers_align.align512':
        assert len(got['results']) == 512 and got['results'][1]['speaker'] == 's1'
    elif batch == 'speakers_align.stats512':
        assert len(got['original']) == 12 and len(got['merged']) == 11
    elif batch == 'speakers_align.quality512':
        assert got == {'quality': 'ok', 'reason': ''}
    elif batch == 'agent_highlights.mixed256':
        assert [len(g['items']) for g in got['groups']] == [60, 25, 15]
    elif batch in ('agent_highlights.ties512', 'agent_highlights.urgent128'):
        assert len(got['groups'][0]['items']) == (25 if batch.endswith('ties512') else 128)
    elif batch == 'todo_push.options512':
        assert got['todo']['options'] == ['E', 'choice 0', 'choice 1', 'choice 2']
