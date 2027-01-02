"""Host-only expansion for Rust, C11, JVM and ArkTS. Never load the library under test.

Keep the checked-in name lists separate from the source rows in the expanded manifest.
Only the inputs use a time zone database. All bucket membership, order, boundaries,
statistics, verdicts, field values and refusal categories come from the shared tables.
"""
import json
import sys
from datetime import date, datetime, time, timedelta, timezone
from pathlib import Path
from zoneinfo import ZoneInfo

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parents[2] / 'spec/fixtures'
KEYS = ('overdue', 'due_today', 'later')


def read(path):
    return json.loads(path.read_text(encoding='utf-8'))


def row(name, request, expected):
    return {'name': name, 'input': request, 'expected': expected}


def instant(raw):
    return datetime.fromisoformat(raw.replace('Z', '+00:00'))


def local(at):
    return at.isoformat().replace('+00:00', 'Z')


def ms(at):
    return int(at.timestamp() * 1000)


def resolve(case):
    zone = timezone.utc if case['zone'] == 'Local' else ZoneInfo(case['zone'])
    now = instant(case['now']).astimezone(zone)

    def start(day):
        # Earlier occurrence on folds. Round-trip the imaginary midnight through UTC
        # for the two midnight jumps. Resolve tomorrow separately, never by adding 24h.
        midnight = datetime.combine(day, time.min, zone)
        return midnight.astimezone(timezone.utc).astimezone(zone)

    items, meta = [], []
    for item in case['items']:
        entry = {'id': item['id'], 'open': item.get('open', True) and not item.get('done_at')}
        client = {'id': item['id'], 'done': not entry['open'], 'failedStart': False, 'hasDue': False}
        if 'someday_until' in item:
            until = instant(item['someday_until']).astimezone(zone)
            entry['someday_until'] = local(until)
            client['someday'] = until > now
        if item.get('due_at') or item.get('due_date'):
            all_day = not item.get('due_at')
            if all_day:
                day = date.fromisoformat(item['due_date'])
                at = start(day + timedelta(days=1))
            else:
                at = instant(item['due_at']).astimezone(zone)
                day = at.date()
            first = start(day)
            entry['due'] = {'due_day': local(first), 'due_at': local(at), 'all_day': all_day}
            client.update(hasDue=True, allDay=all_day, dueAtMs=ms(first if all_day else at),
                          dueDayMs=ms(first), dueEndMs=ms(at))
        items.append(entry)
        meta.append(client)
    request = {'operation': 'groups', 'now': case['now'], 'today': local(start(now.date())),
               'zone': case['zone'], 'items': items}
    fallback = {'operation': 'fallback', 'now_ms': ms(now), 'tomorrow_ms': ms(start(now.date() + timedelta(days=1))),
                'items': meta}
    return request, fallback


def due(cases):
    for case in read(FIXTURES / 'due-groups/cases.json')['cases']:
        name = case['name']
        request, fallback = resolve(case)
        groups = [{'key': key, 'total_count': len(case[key]), 'visible_count': len(case[key]),
                   'todo_ids': case[key]} for key in KEYS]
        expected = {'groups': groups}
        if case['next_boundary']:
            expected['next_boundary'] = case['next_boundary']
        expected['zone'] = case['out_zone']
        if 'json' in case:
            assert json.dumps(expected, separators=(',', ':')) == case['json']
        for reader in ('board', 'personal', 'calendar'):
            cases['due_' + reader].append(row(name, dict(request, reader=reader), expected))
        ids = [item for key in KEYS for item in case[key]]
        undated = {item['id'] for item in case['items'] if not item.get('due_at') and not item.get('due_date')}
        undated_ids = [item for item in ids if item in undated]
        buckets = [dict(key=k, titleKey='todo_due_group_' + k, displayCount=len(case[k]), ids=case[k])
                   for k in KEYS if case[k]]
        visible = dict(buckets=buckets, bucketedIds=ids, undatedIds=undated_ids, undatedCount=len(undated_ids))
        join = dict(operation='join', groups=groups, items=fallback['items'], narrowed=False)
        cases['due_join'].append(row(name, join, dict(visible, usedServerBuckets=True)))
        cases['due_fallback'].append(row(name, fallback, dict(visible, usedServerBuckets=False)))
    for name, left, tried, expected in [
        ('absent', None, 0, None), ('long step', 21600001, 0, 21600000), ('exact step', 21600000, 0, 21601000),
        ('before', 1, 0, 1001), ('at', 0, 0, 1000), ('late', -1, 0, 1000),
        ('retry', -1, 1, 60000), ('last retry', -1, 2, 60000), ('stop', -1, 3, None),
    ]:
        cases['due_wait'].append(row(name, dict(operation='wait', boundary_ms=left, now_ms=0, tried=tried), expected))


def decay(cases):
    for case in read(FIXTURES / 'attention-decay/cases.json'):
        request = {key: case[key] for key in ('config', 'now', 'events')}
        for stat in case['want_stats']:
            if stat['ignore_rate'] is not None:
                stat['ignore_rate'] = float(stat['ignore_rate'])  # C and JVM compare numeric spellings too.
        expected = dict(stats=case['want_stats'], reads=int(case['config'].get('assistant', {}).get('attention_decay', False)),
                        writes=case['want_writes'], pruned=case['want_pruned'])
        cases['stats'].append(row(case['name'], {'stats': request}, expected))
    for case in read(FIXTURES / 'attention-decay-policy/cases.json'):
        request = {key: case[key] for key in ('config', 'notice', 'stats')}
        action = case['want_action']
        advice = None
        if case['want_suggestion']:
            stat, = case['stats']
            advice = dict(source_key=stat['source_key'], kind=stat['kind'], ignore_rate=stat['ignore_rate'],
                          resolved=stat['acted'] + stat['dismissed'] + stat['timeout'], recommended_action='held')
        audited = int(action in ('held', 'silent'))
        expected = dict(action=action, suggestion=advice, reads=case['want_reads'], restore_reads=audited, audit_writes=audited)
        cases['policy'].append(row(case['name'], {'policy': request}, expected))


def scroll(cases):
    records = read(FIXTURES / 'screen-input/records.json')
    for item in records['valid']:
        fields = {key: item[key] for key in ('kind', 'phase', 'momentum', 'dy', 'dx')}
        raw = item['hex']
        canonical = raw[:10] + '000000' + raw[16:]
        cases['decode'].append(row(item['name'], dict(operation='decode', hex=raw), dict(fields, hex=canonical)))
        cases['encode'].append(row(item['name'], dict(fields, operation='encode'), canonical))
    for item in records['invalid']:
        cases['invalid'].append(row(item['name'], dict(operation='decode', hex=item['hex']), {'error': item['error']}))


if __name__ == '__main__':
    manifest = read(HERE / 'due_decay_scroll_manifest.json')
    cases = {k: [] for k in ('due_board', 'due_personal', 'due_calendar', 'due_join', 'due_fallback', 'due_wait',
                              'stats', 'policy', 'decode', 'encode', 'invalid')}
    due(cases)
    decay(cases)
    scroll(cases)
    json.dump({'manifest': manifest, 'cases': cases}, sys.stdout, separators=(',', ':'))
