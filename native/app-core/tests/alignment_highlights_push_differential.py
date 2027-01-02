"""Compare deterministic inputs with the real Go readers. No generated fixtures or server edits."""
import itertools
import json
import os
from pathlib import Path
import random
import struct
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
PACKAGES = {
    'speakers_align': 'internal/recordingspeakers/recordingspeakersadapt',
    'agent_highlights': 'internal/assistant/agenthighlights/agenthighlightsadapt',
    'todo_push': 'internal/hub/pushburst',
}
NOW = '2026-12-07T12:00:00Z'
ZERO = '0001-01-01T00:00:00Z'


def fixtures(file):
    for case in json.loads((ROOT / 'spec/fixtures' / file).read_text())['cases']:
        yield dict(operation=case['kind'], input=case['input']) if 'kind' in case else case['input']


def sparse_timelines():
    # Go slices can be omitted or null independently. Include nonempty siblings
    # to distinguish no coverage (hole) from covered silence (no_overlap).
    absent = object()
    raw = [[0, 2, 'a']]
    turns = [[0, 2, 's1']]
    timeline = dict(turns=turns, covered=[[0, 3]], segments=[dict(start=0, end=2, source='hub')])
    for op, required, lists in [
        ('number', {}, dict(raw_turns=raw)),
        ('pair', dict(next=2, people=[dict(id='s1', name='A')]), dict(raw_turns=raw, prev_turns=turns)),
        ('trim', dict(length=1), dict(turns=turns)),
        ('align', dict(timing='exact', quality='ok'), timeline),
        ('stats', dict(timing='exact'), timeline),
        ('quality', dict(timing='exact', duration=100, attendees=3), timeline),
    ]:
        for values in itertools.product(*([absent, None, [], rows] for rows in lists.values())):
            supplied = {k: v for k, v in zip(lists, values) if v is not absent}
            yield dict(operation=op, input={**required, **supplied})
        for key in lists:
            yield dict(operation=op, input={**required, **lists, key: {}})


def intervals():
    yield from fixtures('speakers-align/cases.json')
    yield from sparse_timelines()
    rng = random.Random(53152)
    people = [dict(id='s10', name='  A  ', me=True), dict(id='s2'), dict(id='s3', merged_into='s2')]
    # Include empty snapshots, duplicate and overlapping spans, holes and numeric/lexical ties.
    for i in range(600):
        def turns(ids):
            return [[t, t + rng.choice([0.1, 1, 5, 10, 20, 25, 45]), rng.choice(ids)]
                    for t in rng.choices(range(0, 150, 5), k=rng.randrange(16))]
        raw = turns(['c2', ' c2 ', 'c10', 'z', 'β'])
        prev = turns(['s1', 's2', 's3', 's10', 's20'])
        yield dict(operation='number', input=dict(raw_turns=raw))
        yield dict(operation='pair', input=dict(raw_turns=raw, prev_turns=prev, next=11, people=people))
        yield dict(operation='trim', input=dict(turns=prev, length=i % 150))
        segments = [dict(start=t, end=t + rng.choice([0, 0.9, 1, 2, 8, 40]), source=rng.choice(['hub', 'device']),
                         text=rng.choice(['a long English sentence', '界' * 8, '々' * 7]), echo=rng.random() < 0.15)
                    for t in rng.choices(range(0, 180, 5), k=rng.randrange(15))]
        coverage = rng.choice([[], [[0, 300]], [[5, 50], [60, 80], [30, 64], [90, 100]], [[0, 0], [50, 160]]])
        base = dict(turns=prev, covered=coverage, timing=rng.choice(['exact', 'turn', 'spread']), next=11,
                    people=people, segments=segments)
        yield dict(operation='align', input=dict(base, quality=rng.choice(['ok', 'low'])))
        yield dict(operation='stats', input=base)
        yield dict(operation='quality', input=dict(base, duration=rng.choice([0, 150, 200]), attendees=i % 9))
    line = dict(start=0, end=10, source='hub')
    base = dict(turns=[[0, 10, 's1']], covered=[[0, 200]], timing='exact', segments=[line],
                people=[dict(id='s1'), dict(id='s2')], next=3)
    for tick in range(-24, 25):
        d = tick * 1e-10
        yield dict(operation='pair', input=dict(prev_turns=[[0, 10, 's2'], [0, 10 + d, 's10']],
                                                raw_turns=[[0, 11, 'a'], [0, 10, 'b']]))
        yield dict(operation='pair', input=dict(prev_turns=[[0, 10, 's1']], raw_turns=[[5 + d, 15 + d, 'c']]))
        for spans, covered in [([[0, 7 + d, 's1'], [7 + d, 10, 's2']], [[0, 10]]),
                               ([[0, 1 + d, 's1']], [[0, 5 + d]]), ([[0, 5, 's10'], [5, 10 + d, 's2']], [[0, 10]])]:
            yield dict(operation='align', input=dict(base, turns=spans, covered=covered, quality='ok'))
        yield dict(operation='stats', input=dict(base, turns=[[0, 20 + d, 's1']]))
        for time, coverage, share in [(60 + d, 100, 30), (100, 100 + d, 50), (100, 100, 95 + d)]:
            yield dict(operation='quality', input=dict(base, duration=200, attendees=3, covered=[[0, coverage]],
                                                       turns=[[0, share, 's1'], [share, time, 's2']]))
        for text in ['', '界' * 7, '界' * 8, '〇' * 8, '𠀀' * 8, 'あ' * 9]:
            segment = dict(start=80, end=82 + d, source='hub', text=text)
            yield dict(operation='quality', input=dict(base, duration=100, attendees=2, segments=[segment],
                                                       turns=[[0, 60, 's1']]))
    for patch in [dict(merged_into=''), dict(merged_into=None), dict(me=None, minor=None), dict(name=None)]:
        yield dict(operation='pair', input=dict(next=2, people=[dict(id='s1', **patch)], prev_turns=[], raw_turns=[]))
    for bad in [[0, 0, 'a'], [-1, 5, 'a'], [2, 1, 'a'], [0, 2, '  '], [0, 1], [0, '1', 'c']]:
        yield dict(operation='number', input=dict(raw_turns=[bad]))
    for patch in [dict(next=2), dict(next=-1), dict(people=[dict(id='s1', merged_into='s2')]), dict(timing='future'),
                  dict(people=[dict(id='s1', minor=True, merged_into='s1')]), dict(turns=[[0, 1, 's01']]),
                  dict(covered=[[1, 0]]), dict(people=[dict(id='s2'), dict(id='s2')])]:
        yield dict(operation='stats', input={**base, **patch})
    for segment in [dict(line, start=-1), dict(line, end=-1), dict(line, start=11), dict(line, source='future')]:
        yield dict(operation='align', input=dict(base, quality='ok', segments=[segment]))
    yield dict(operation='align', input=dict(base, quality='future'))
    yield dict(operation='quality', input=dict(base, duration=100, attendees=-1))


def inventories():
    yield from fixtures('agent-highlights/ranking.json')
    rng = random.Random(6793)
    def snapshot(*rows):
        return dict(now=NOW, records=rows)
    def record(key, **values):
        return dict(machine_id='m', session_id=key, **values)
    yield snapshot()
    yield dict(now=NOW, records=None)
    yield snapshot(None, {}, dict(session=None), dict(session=record('present', state='working')))
    times = [None, ZERO, NOW, '2024-11-17T10:00:00Z', '2026-12-07T20:00:00.123456789+08:00',
             '2026-12-07T11:00:00.0001234Z', '2026-12-06T00:00:00Z', '2026-12-08T00:00:00Z']
    for day in [6, 4, 0]:  # 24h, 72h and 7d; equality and both one-nanosecond neighbors.
        date = f'2026-12-0{day}' if day else '2026-11-30'
        times.extend(date + 'T' + h for h in ['11:59:59.999999999Z', '12:00:00Z', '12:00:00.000000001Z'])
    for at, flags in itertools.product(times, range(32)):
        yield snapshot(*[dict(session=record(f's{j}', state=state, updated_at=at, turn_error=err, seen_at=at),
                              muted=bool(flags & 1), supervised=bool(flags & 2), external=bool(flags & 4),
                              pin_space=bool(flags & 8), pin_session=bool(flags & 16),
                              last_user_msg_at=at if j == 1 else None, last_opened_at=at if j == 2 else None)
                         for j, (state, err) in enumerate([('idle', 'stop'), ('idle', ''), ('offline', '')])])
    for i in range(900):
        rows = []
        for j in range(rng.randrange(2, 18)):
            def chance():
                return rng.randrange(6) == 0
            session = record(str(j), updated_at=rng.choice(times), seen_at=rng.choice(times),
                             status=rng.choice(['unknown', 'offline', 'working']),
                             state=rng.choice(['working', 'needs_you', 'idle', 'offline', 'unread', 'new']),
                             awaits_reply=chance(), quiet=chance(), woke_by_task=chance(),
                             turn_error='x' if chance() else '', pending_interactions=int(chance()),
                             last_text='🐾' * (i % 220), background_waiting=chance(),
                             activity='a\n   short\tline' if chance() else '', tags=['omitted'], queued=['omitted'])
            if not chance():
                reason = dict(kind=rng.choice(['unseen', 'just_finished', 'asks', 'background', 'not_running', 'new']),
                              unseen=chance(), waiting=chance())
                session['view'] = dict(phase=rng.choice(['needs_you', 'working', 'done', 'error', 'idle', 'next']),
                                       rank=rng.choice([-1, 0, 1, 9, 10, 1010]), counted=chance(), reason=reason)
            rows.append(dict(session=session, seen_at=rng.choice(times), last_opened_at=rng.choice(times),
                             last_user_msg_at=rng.choice(times), open_ema=rng.choice([-1, 0, 0.4, 1, 77, rng.random()*12]),
                             pin_session=chance(), pin_space=chance(), muted=chance(), todo_open=chance(),
                             todo_urgent=chance(), todo_title='  choice  ', direction_member=chance(), direction_title='  plan ',
                             supervised=chance(), external=chance()))
        yield snapshot(*rows)
    for field, value in [('archived', True), ('assistant', True), ('is_subagent', True), ('deleted', True),
                         ('hidden_by_directory', True), ('folded_under', 'root'), ('host', 'botmux'),
                         ('pane_id', 'botmux:a'), ('session_id', 'pane:botmux:a'), ('session_id', ' '),
                         ('parent_thread_id', 'p'), ('root_session_id', 'r'), ('parent_session_id', 'p')]:
        row = dict(record('a', agent='codex', state='working'), **{field: value})
        yield snapshot(dict(session=row), dict(session=record(row['session_id'], state='needs_you')))
    for n in [14, 15, 16, 24, 25, 26, 80]:
        for state in ['idle', 'working', 'needs_you']:
            rows = [dict(session=dict(machine_id=f'm{i%3}', session_id=f's{i//3}', state=state),
                         supervised=i%2 == 0, last_opened_at='2026-12-04T12:00:00Z',
                         open_ema=0.01*(i%12)) for i in range(n)]
            rng.shuffle(rows)
            yield snapshot(*rows)
    yield snapshot(dict(session=record('test', state='working', view={'phase':'working', 'rank':0},
                                        manager='m', background_stalled_since='2026-12-07T10:00:00.1Z',
                                        children={'total':3, 'workers':2, 'sides_unread':1}, todo={'id':'t', 'title':'T'},
                                        work={'phase':'working', 'running':3}, ports=[{'port':1234}], rev=9)))
    # Check sparse subrecords, data omitted by sessionSummary, explicit pointer flags,
    # the full reason object and generated current_summary separately from ranking.
    for i in range(128):
        row = record(str(i), state='working', started_by_persona=bool(i & 1), title_manual=bool(i & 2),
                     space_role='home' if i & 4 else 'future', title='Example', tags=['not copied'],
                     updated_at='2026-12-07T21:30:00.12000+09:30', activity=' x ' * i,
                     last_text='🪴' * 230, rev=i, assistant=False,
                     view=dict(phase='done', reason=dict(kind='future', unseen=True, n=i, args={'k':'v'},
                                                        resets_at=NOW, ignored=True)),
                     children=dict(total=i, sides=2, private=True),
                     ports=[dict(port=i, process='tool', pid=0, ignored=True)],
                     capabilities=dict(send=True, rewind=False, close=False, ignored=True,
                                       permission_modes=['plan', 'new', 'default', 'plan'],
                                       queue_withdraw=[dict(client_msg_id='key')], takeover=dict(app_owned=True)),
                     todo=dict(id='t', extra='x', supervised=bool(i & 8)),
                     work=dict(running=i, agent={'machine_id':'m'}, artifacts=[{'kind':'pr'}],
                               questions=[dict(question='?', options=[dict(label='a')])], closeout={}, ci={}),
                     tool_loop=dict(count=i), goal=dict(tokens_used=i), loop=dict(ticks=i), plan=dict(items=[{}]))
        yield snapshot(dict(session=row))
    for key, value in [('rev', False), ('workspace_id', []), ('ports', [1]), ('start_error_args', {'x':2}),
                       ('children', dict(total='1')), ('capabilities', dict(send='yes')), ('todo', []),
                       ('view', dict(phase='done', reason=dict(unseen=0))), ('activity_at','not-a-date')]:
        yield snapshot(dict(session=record('bad', state='working', **{key: value})))
    for bad in [dict(last_opened_at='broken'), dict(open_ema='bad'), dict(muted=1)]:
        yield snapshot(dict(session=record('a'), **bad))
    for view in [dict(phase='working', rank=0, counted=None), dict(phase=None, rank=None),
                 dict(phase='working', rank=None, reason={'kind': None}), dict(rank=None, counted=True)]:
        yield snapshot(dict(session=record('a', state='working', view=view)))
    for field in ['started_by_persona', 'quiet', 'turn_error', 'title', 'pending_interactions', 'folded_under',
                  'archived', 'source_kind', 'is_subagent', 'session_id', 'machine_id', 'last_text', 'awaits_reply']:
        yield snapshot(dict(session={**record('a', state='working'), field: None}))
    for field in ['muted', 'open_ema', 'pin_session', 'pin_space', 'todo_title', 'direction_member', 'supervised']:
        yield snapshot(dict(session=record('a', state='working'), **{field: None}))
    for modes in [['plan', None], [None, 'auto', 'auto'], 1, ['auto', 1], [], None]:
        yield snapshot(dict(session=record('a', state='working', capabilities={'permission_modes': modes},
                                           work={'questions': [{'options': []}, {'options': None}, {}, None],
                                                 'closeout': {'did': [None, 'done']}}, start_error_args={'k': None},
                                           updated_at='2026-12-07T12:00:00-00:00', state_since='0001-01-01T00:00:00+00:00'),
                            last_opened_at='1970-01-01T00:00:00Z'))
    yield dict(now='bad', records=[])


def decisions():
    yield from fixtures('todo-push/todo_decide_push.json')
    base = dict(id='t', recommend='B', asked_at='2026-01-01T00:30:00.012340000+01:00', ask='choice')
    for rule, labels, recommend, owner in itertools.product(
        [None, '', 'answer', 'open_only', 'future', 'Answer', ' '],
        [[], [''], ['B', 'B', ' A ', 'A'], ['a', 'b', 'c', 'd', 'B'], ['\t', '　', ' '],
         ['A', '👩‍💻' * 160, 'B'], ['line\nbreak', '<a&b>', 'x\u2028z', '\0']],
        ['B', ' A ', 'missing', '', '<a&b>', '👩‍💻' * 160], ['', 'm', 'other']):
        todo = dict(base, recommend=recommend, options=labels, responses=['no'])
        if rule is not None:
            todo['lockscreen'] = rule
        yield dict(owner=owner, todo=todo)
    for rule, link in itertools.product(['', 'answer', 'future'], [
            'HTTPS://example.com', 'https:///bad', ' https://例.jp/a ', 'http://user:p@example.org/p',
            'http://:88', 'http://example.org:123456/a', 'https://[::1]', 'javascript:alert(0)', 'other://x',
            'https://bad:port/', 'http://a:1:2/', 'https://bad\\host', 'https://a/b c', 'https://a/b，',
            'https://a/?q=%ZZ', 'https://a/%xx', 'https://a/#x%zz', 'https://%64omain.invalid',
            'https://a/b#ok', 'https://a/?x=1&y=2', 'https://a/?key=🐾', 'http://é@example.org/',
            'https://example.com/#a\x01', 'https://example.com/#\x7f', 'https://example.com/a\x0b',
            'https://example.com/?a\x01', 'https://example.com/a\x7f', 'https://example.com/p\\a',
            'https://example.com/?a b', 'https://example.com/#x\x0by',
    ] + [f'https://%{n:02X}.example.org/' for n in range(256)]):
        yield dict(owner='m', todo=dict(base, lockscreen=rule, link=link))
    for fields in [dict(lockscreen=None, options=['A']), dict(LOCKSCREEN='open_only'), dict(LockScreen='later'),
                   dict(LOCKSCREEN='answer', OPTIONS=[None, 'B']),
                   dict(lockscreen='answer', options=None), dict(lockscreen='answer', ask=None, link=None, responses=[None])]:
        yield dict(owner='m', todo={**base, **fields})
    for stamp in ['2026-01-01T1:01:59Z', '2026-12-07t00:00:00z', '2026-12-07T00:00:00,901Z', '2026-12-07T00:00:00.999999999999-05:00']:
        yield dict(owner='m', todo=dict(base, asked_at=stamp))
    for bad in [[], 42, 'wrong']:
        yield dict(owner='m', todo=bad)
    for patch in [dict(asked_at='later'), dict(options=[1]), dict(recommend=False), dict(lockscreen={'answer':None})]:
        yield dict(owner='m', todo={**base, **patch})


def encode(value):
    return json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(',', ':')).encode()


def go_readers(directory, requests):
    server = ROOT / 'server'
    overlay = directory / 'overlay.json'
    files = {}
    for kind, pkg in PACKAGES.items():
        (directory / f'{kind}.json').write_bytes(encode(requests[kind]))
        files[str(server / pkg / f'native_{kind}_test.go')] = str(HERE / f'{kind}_go_test.go')
    overlay.write_bytes(encode({'Replace': files}))
    tests = 'NativeAlignmentReference|NativeHighlightsReference|NativeDecisionReference|SpeakersAlignFixtures|RankingFixtures|DecisionPushFixtures|OlderManagersDecisionPushIsUnchanged'
    subprocess.run([sys.executable, 'scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server',
                    'test', '-count=1', '-overlay', overlay, '-run', f'^Test({tests})$',
                    *('./' + pkg for pkg in PACKAGES.values())], cwd=ROOT, check=True,
                   env=dict(os.environ, PERSONA_CONTRACT_TRACE=str(directory)))
    return {kind: json.loads((directory / f'{kind}.go.json').read_bytes()) for kind in PACKAGES}


def rust_replies(kind, rows):
    # host_replay command 12. Keep the raw response for byte-exact push checks.
    frames = bytearray()
    for row in rows:
        body = encode(dict(kind=kind, input=row))
        frames.extend(struct.pack('<IB', len(body)+1, 12))
        frames.extend(body)
    output = subprocess.run([os.environ['PERSONA_CORE_HOST_REPLAY']], input=frames, stdout=subprocess.PIPE,
                            check=True, timeout=180).stdout
    pos = 0
    for _ in rows:
        size, tag = struct.unpack_from('<IB', output, pos)
        data = output[pos+5:pos+4+size].decode()
        pos += 4+size
        if tag == 2 and kind + ':' in data:
            yield None
        elif tag == 1:
            yield data if kind == 'todo_push' else json.loads(data)
        else:
            raise ValueError((tag, data))
    if output[pos:] != struct.pack('<IB', 1, 6):
        raise ValueError('missing end record or unexpected output')


def compare(actual, expected, path):
    if isinstance(actual, dict) and isinstance(expected, dict):
        if actual.keys() != expected.keys():
            raise ValueError(f'{path} keys: {actual.keys() ^ expected.keys()}')
        for key in actual:
            compare(actual[key], expected[key], f'{path}.{key}')
    elif isinstance(actual, list) and isinstance(expected, list):
        for i, (a, b) in enumerate(zip(actual, expected, strict=True)):
            compare(a, b, f'{path}[{i}]')
    elif actual != expected or isinstance(actual, bool) != isinstance(expected, bool):
        raise ValueError(f'{path}: Rust {actual!r} != Go {expected!r}')


def main(directory):
    requests = dict(speakers_align=list(intervals()), agent_highlights=list(inventories()), todo_push=list(decisions()))
    results = go_readers(directory, requests)
    for kind, rows in requests.items():
        refusals = 0
        for i, (actual, expected) in enumerate(zip(rust_replies(kind, rows), results[kind], strict=True)):
            # Session's Go compatibility encoder writes both unset time.Time fields.
            # Restore only those absent keys on the compact side, not a whole missing summary.
            if kind == 'agent_highlights' and actual is not None:
                for group in actual['groups']:
                    for item in group['items']:
                        for key in ['seen_at', 'state_since']:
                            item['summary'].setdefault(key, ZERO)
            compare(actual, expected, f'{kind}[{i}]')
            refusals += expected is None
        if not 0 < refusals < len(rows):
            raise ValueError(f'{kind}: need both accepted and refused cases')
        print(f'{kind}: {len(rows)} comparisons ({refusals} refusals), 0 differences')


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(prefix='core-snapshots-') as tmp:
        main(Path(tmp))
