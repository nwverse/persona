"""Meeting, capability and snapshot requests shared by all four Release hosts (#53352).

Use the same build and interleaving procedure as the projection batches in the app-core README.
The caller supplies the windows: one line, one job code, one readiness snapshot or one push per call.
"""
import json
import math
from pathlib import Path

HERE = Path(__file__).resolve().parent
NOW = '2026-12-07T12:00:00Z'
PROBLEMS = 'meeting_transcription_problems'
COUNTS = dict(meeting_echo=25, meeting_transcription_problems=16, capability_matrix=6,
              speakers_align=23, agent_highlights=4, todo_push=8)
BATCHES = {
    'meeting_echo': ('cases', 'recording2048', 'dense128', 'unicode64', 'edges'),
    PROBLEMS: ('cases', 'window512', 'escaped'),
    'capability_matrix': ('cases', 'states64', 'fleet512'),
    'speakers_align': ('cases', 'number512', 'pair1024', 'sparse512', 'dense96', 'trim1024',
                       'align512', 'stats512', 'quality512'),
    'agent_highlights': ('cases', 'mixed256', 'ties512', 'urgent128', 'caps'),
    'todo_push': ('cases', 'decisions128', 'links', 'options512'),
}


def fixtures(root):
    manifest = {}
    for prefix in ('meeting_capabilities', 'alignment_highlights_push'):
        manifest.update(json.loads((HERE / f'{prefix}_manifest.json').read_bytes()))
    assert manifest.keys() == COUNTS.keys()
    suites = {}
    for name in COUNTS:
        file = {'agent_highlights': 'ranking', 'todo_push': 'todo_decide_push'}.get(name, 'cases')
        doc = json.loads((root / name.replace('_', '-') / f'{file}.json').read_bytes())
        rows = doc['cases']
        assert doc['version'] == 1 and [r['name'] for r in rows] == manifest[name]
        if name == PROBLEMS:
            # Exercise both entry shapes, including the display-only rows.
            rows = [dict(input={key: r[key]}, expected=dict(problem=r['problem'], kind=r['kind']))
                    for r in rows for key in ('extension_code', 'problem') if key in r]
        elif name == 'speakers_align':
            rows = [dict(input=dict(operation=r['kind'], input=r['input']), expected=r['expected']) for r in rows]
        suites[name] = rows
    return suites


def echo(text, spans, start=1, end=2):
    return dict(line=dict(start=start, end=end, text=text), spans=spans)


def playback(n, line, other):
    spans = [dict(start=i / n, end=2 + i / n, text=other) for i in range(n)]
    spans[-1]['text'] = line
    return echo(line, spans)


def readiness(mask):
    keys = ('model_configured', 'launcher_installed', 'hub_online', 'push_enabled', 'channel_connected', 'work_queued')
    return {key: bool(mask & (1 << i)) for i, key in enumerate(keys)}


def pairing(n, tracks, dense=False):
    # Descending input, lexical cluster ties, numeric ID ties and several turns per track.
    raw, prev = [], []
    for i in reversed(range(n)):
        at = 0 if dense else i * 2
        label = i % tracks
        raw.append([at, at + 1.75, f' c{label:04} '])
        prev.append([at, at + 1.5, f's{label + 1}'])
    return dict(operation='pair', input=dict(raw_turns=raw, prev_turns=prev, next=tracks + 1,
                                             people=[dict(id=f's{i + 1}') for i in range(tracks)]))


def timeline(op, n):
    people = [dict(id=f's{i + 1}') for i in range(12)]
    people[1]['merged_into'] = 's1'
    people[3]['minor'] = True
    data = dict(timing='exact', people=people, next=13,
                turns=[[i * 2, i * 2 + 2.25, f's{i % 12 + 1}'] for i in range(n)],
                covered=[[i * 2, i * 2 + 1.75] for i in reversed(range(n))],
                segments=[dict(start=i * 2, end=i * 2 + 2, source='device', echo=i % 17 == 0) for i in range(n)])
    if op == 'align':
        data.update(quality='ok')
    if op == 'quality':
        data.update(duration=n * 2, attendees=6)
    return dict(operation=op, input=data)


def inventory(n, state=None):
    records = []
    for i in reversed(range(n)):
        row = dict(machine_id=f'm{i % 4}', session_id=f's{i // 4:04}', state=state or 'working')
        signals = dict(session=row)
        if state == 'idle':
            signals.update(muted=True, last_opened_at=NOW)
        elif not state:
            row.update(updated_at=NOW, last_text='Updated 🦀 ' * 6, title=f'Task {i}', archived=i % 19 == 0,
                       view=dict(phase=('working', 'idle', 'done', 'needs_you')[i % 4], rank=i % 7,
                                 counted=i % 4 == 3, reason=dict(kind='unseen', unseen=True)))
            signals.update(last_user_msg_at='2026-12-06T11:20:00Z', last_opened_at='2026-12-07T08:00:00Z',
                           pin_space=i % 11 == 0, open_ema=i % 13 / 3, muted=i % 4 == 1, supervised=i % 9 == 0)
        records.append(signals)
    return dict(now=NOW, records=records)


LINKS = ('https://example.org/a%20b?q=%zz', 'http://a:1:2/', 'http://:88', 'https://example.org:443/x#%FF',
         'https://example.org:port/', ' https://example.org/é ', 'https://%41.example.org/', 'https://%FF.example.org/',
         'https://example.org/%xy', 'https://example.org/#%xy', 'https://example.org/?x=1&y=2',
         'https://example.org/a\x01', 'https://example.org/#a\x01', 'https://example.org/a，', 'other:example')


def decision(i, link='https://example.org/choice', rule='answer'):
    return dict(owner='manager', todo=dict(id=f't{i}', asked_at='2026-12-07T13:00:00.125+01:00',
                                           recommend='E', options=['A', 'A', 'B', 'C', None, 'D', 'E'],
                                           responses=['later'], ask='Choose <one> & confirm', link=link, lockscreen=rule))


def loads(name, cases):
    yield cases
    if name == 'meeting_echo':
        spans = [dict(start=i * 4, end=i * 4 + 2, text='Earlier playback') for i in range(2048)]
        yield [echo('earlier playback', spans, 8189, 8190)]
        yield [playback(128, 'Check the final release notes', 'Check one other build and test the result')]
        yield [playback(64, 'Ｃａｆé カフェ🦀 2026', 'cafe\u0301 ｶﾞ unrelated 音声')]
        yield [echo('abcdef', [dict(start=t, end=3, text=text)])
               for t in (2.5, math.nextafter(2.5, math.inf)) for text in ('abc', 'abcd', 'abcdef', '')]
    elif name == PROBLEMS:
        yield [cases[(i * 7) % len(cases)] for i in range(512)]
        yield [{key: 'next\n"🦀\\' * 1024} for key in ('problem', 'extension_code')]
    elif name == 'capability_matrix':
        yield [readiness(i) for i in range(64)]
        yield [dict(reversed(list(readiness(i * 37).items()))) for i in range(512)]
    elif name == 'speakers_align':
        yield [dict(operation='number', input=dict(raw_turns=pairing(512, 32)['input']['raw_turns']))]
        yield [pairing(1024, 64)]
        yield [pairing(512, 512)]
        yield [pairing(96, 96, dense=True)]
        yield [dict(operation='trim', input=dict(length=1023, turns=pairing(1024, 12)['input']['prev_turns']))]
        for op in ('align', 'stats', 'quality'):
            yield [timeline(op, 512)]
    elif name == 'agent_highlights':
        yield [inventory(256)]
        yield [inventory(512, 'working')]
        yield [inventory(128, 'needs_you')]
        yield [inventory(n, state) for state, cap in [('working', 25), ('idle', 15)] for n in (cap - 1, cap, cap + 1)]
    elif name == 'todo_push':
        yield [decision(i, LINKS[i % len(LINKS)], ('', 'answer', 'open_only', 'future')[i % 4]) for i in range(128)]
        yield [decision(i, link) for i, link in enumerate(LINKS)]
        request = decision(0)
        request['todo']['options'] = [f'choice {i}' for i in range(511)] + ['E']
        yield [request]


def batches(suites):
    for domain, names in BATCHES.items():
        cases = [r['input'] for r in suites[domain]]
        for name, rows in zip(names, loads(domain, cases), strict=True):
            yield f'{domain}.{name}', rows
