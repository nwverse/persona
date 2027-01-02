"""Identical request bytes for the Rust, host codec and C11 reader benchmarks.

Only use the checked-in examples and invented data. Never feed real provider links
into a benchmark. Keep answers and input construction out of the timed batches.
"""
import json
from pathlib import Path
import struct
import subprocess
import sys

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parents[2] / 'spec/fixtures'
COUNTS = dict(session_info=53, provider_import_link=61, inbox_sources=7, bot_sessions=30,
              passed_up_cards=13, chat_export=5, due_groups=54, attention_decay=15, screen_input=24)


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'), allow_nan=False).encode()


def fixtures():
    def expand(script):
        return json.loads(subprocess.check_output([sys.executable, '-I', HERE / script]))['cases']

    lookups = expand('session_provider_inbox_cases.py')
    dates = expand('due_decay_scroll_cases.py')
    suites = {
        'session_info': {k: lookups[k] for k in ('detail', 'errors', 'server')},
        'provider_import_link': {k: lookups[k] for k in ('links', 'encode')},
        'inbox_sources': {k: lookups[k] for k in ('presence', 'options')},
        'due_groups': {k: v for k, v in dates.items() if k.startswith('due_')},
        'attention_decay': {k: dates[k] for k in ('stats', 'policy')},
        'screen_input': {k: dates[k] for k in ('decode', 'encode', 'invalid')},
    }
    manifest = json.loads((HERE / 'chat_projections_manifest.json').read_bytes())
    for domain, names in manifest.items():
        doc = json.loads((FIXTURES / domain.replace('_', '-') / 'cases.json').read_bytes())
        rows = doc['cases']
        assert [r['name'] for r in rows] == names
        if domain == 'chat_export':
            rows = [dict(input=dict(meta=doc['meta'], words=doc['words'], time='utc', items=r['items'],
                                    work=r['work'], partial=r['partial']), expected=r['markdown']) for r in rows]
        suites[domain] = {'cases': rows}
    assert {d: sum(map(len, s.values())) for d, s in suites.items()} == COUNTS
    return suites


def cards(n):
    sessions = [dict(machine_id='hub', session_id=f's{i}', assistant=True, space_name=f'team{i % 5}',
                     session_hidden=i % 19 == 0) for i in range(n)]
    interactions = [dict(id=f'card-{i}', machine_id='hub', session_id=f's{i % n}', kind='question',
                         folded_under=f's{(i + 1) % n}', delegate={'what': 'Ready?'}, delegating=i % 17 == 0,
                         mirror_of='original' if i % 13 == 0 else '') for i in reversed(range(2 * n))]
    return dict(main='main', lead='s1', manager='assistant', sessions=sessions, interactions=interactions,
                mutes=dict(spaces=['hub/team1'], allowed=['hub/s1'], sessions=['hub/s2']))


def work(count, text):
    for i in range(count):
        yield dict(id=f'u{i}', role='user', kind='text', text='Review this step.', ts='2026-01-01T12:00:00Z')
        yield dict(id=f't{i}', role='assistant', kind='tool_use', tool_use_id=str(i), tool_name='Read',
                   tool_input={'path': f'notes/{i}.md', 'extra': ['A & B', i]})
        yield dict(id=f'r{i}', role='user', kind='tool_result', tool_use_id=str(i), text=text, is_error=i % 7 == 0)
        yield dict(id=f'a{i}', role='assistant', kind='text', text='Done.', withdrawn=i % 5 == 0)


def dates(n):
    # The all-day interval spans a spring transition, not 24 hours.
    start, end = '2026-03-08T00:00:00-05:00', '2026-03-09T00:00:00-04:00'
    items = []
    for i in range(n):
        row = dict(id=f't{i}', open=i % 19 != 0)
        if i % 7:
            day = start if i % 4 else end
            at = end if i % 4 == 1 else day[:11] + f'{(i * 5) % 21 + 3:02}:30:00-04:00'
            row['due'] = dict(due_day=day, due_at=at, all_day=i % 4 == 1)
        if i % 11 == 0:
            row['someday_until'] = '2026-03-08T12:00:00.000000001-04:00'
        items.append(row)
    return dict(operation='groups', reader='personal', zone='America/New_York',
                now='2026-03-08T12:00:00-04:00', today=start, items=items)


def history(n):
    times = ['2026-01-01T23:59:59.999999999Z', '2026-01-02T00:00:00Z', '2026-01-14T12:00:00Z',
             '2026-02-01T00:00:00Z', '2026-02-01T00:00:00.000000001Z']
    events = [dict(source_key=['assistant', 'schedule'][i % 2], kind=['routine_push', 'notify_user'][i // 2 % 2],
                   outcome=['presented', 'acted', 'timeout', 'dismissed'][i // 4 % 4], at=times[i % 5])
              for i in range(n)]
    return dict(stats=dict(config={'assistant': {'attention_decay': True}}, now=times[3], events=events))


def batches(suites):
    def inputs(domain, *keys):
        groups = suites[domain]
        return [r['input'] for k in keys or groups for r in groups[k]]

    yield 'session_info.detail', inputs('session_info', 'detail')
    yield 'session_info.errors', inputs('session_info', 'errors')
    yield 'session_info.server', inputs('session_info', 'server')
    detail = inputs('session_info', 'detail')[0]['input']
    body = dict(detail['body'], transcript_path='/work/log.jsonl', pending_switch={'notes': 'draft ' * 8192})
    yield 'session_info.wide', [dict(operation='detail', input=dict(detail, body=body))]
    yield 'provider_import_link.links', inputs('provider_import_link', 'links')
    copies = inputs('provider_import_link', 'encode')
    yield 'provider_import_link.encode', copies
    models = [dict(id=f'm{i}', name='Model ' + 'x' * 96, context_window=200000) for i in range(256)]
    provider = dict(copies[0]['input']['provider'], models=models, model='m200')
    yield 'provider_import_link.fit256', [dict(operation='encode', input=dict(provider=provider))]
    yield 'inbox_sources.presence', inputs('inbox_sources', 'presence')
    yield 'inbox_sources.options', inputs('inbox_sources', 'options')
    options = [dict(source=f' source{i % 128} ', source_label=f'\ufeffwork{i // 128 % 2} ', name=f'Item {i}')
               for i in range(512)]
    yield 'inbox_sources.options512', [dict(operation='options', input=dict(source_options=options))]
    yield 'bot_sessions.rows', inputs('bot_sessions')
    # One row per call, just like the public reader. Include the older-node question fallback.
    rows = [dict(row=dict(session_id=f's{i}', status='done', updated_at='2026-01-01T11:00:00Z',
                          bot=dict(id='b', name='Helper', home=i % 3 == 0) if i % 2 else None,
                          last_text='Review complete. Proceed?' if i % 4 else 'Review complete.',
                          pending_interactions=int(i % 11 == 0)), seen_at='') for i in range(256)]
    yield 'bot_sessions.rows256', rows
    yield 'passed_up_cards.trays', inputs('passed_up_cards')
    yield 'passed_up_cards.matrix', [cards(256)]
    docs = inputs('chat_export')
    yield 'chat_export.docs', docs
    yield 'chat_export.work128', [dict(docs[0], work=True, items=list(work(128, 'Line 🦀\n' * 12)))]
    yield 'chat_export.clip', [dict(docs[0], work=True, items=list(work(1, 'é🦀' * n))) for n in (1999, 2000, 2001)]
    yield 'due_groups.days', inputs('due_groups', 'due_board', 'due_personal', 'due_calendar')
    yield 'due_groups.client', inputs('due_groups', 'due_join', 'due_fallback')
    yield 'due_groups.wait', inputs('due_groups', 'due_wait')
    yield 'due_groups.items512', [dates(512)]
    yield 'attention_decay.windows', inputs('attention_decay', 'stats')
    yield 'attention_decay.policy', inputs('attention_decay', 'policy')
    yield 'attention_decay.events2048', [history(2048)]
    yield 'screen_input.records', inputs('screen_input')
    yield 'screen_input.decode256', [dict(operation='decode', hex=struct.pack('>5B3xff', 200, 1, 1, 2, i % 4,
                                                                             i / 4, -i / 8).hex()) for i in range(256)]
    yield 'screen_input.encode256', [dict(operation='encode', kind=1, phase=2, momentum=i % 4, dy=i / 4, dx=-i / 8)
                                     for i in range(256)]


if __name__ == '__main__':
    for name, batch in batches(fixtures()):
        for request in batch:
            sys.stdout.buffer.write(name.encode() + b'\t' + encode(request) + b'\n')
