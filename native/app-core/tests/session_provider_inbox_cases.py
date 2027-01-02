"""Expand the unchanged shared cases into one host manifest. Never runs the implementation.

The fixtures specify outcomes for /info. Fill in their associated rows from the same
inputs and the field assertions in SessionInfoFallbackTest, session-info-fallback.ts
and TestResolveInfoSharedFixtureContract. The options fixture has no `expected`:
use the display-label assertions in the HarmonyOS InboxSources test.
"""
import base64
import json
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parents[2] / 'spec/fixtures'
COUNTS = dict(detail=21, errors=18, server=14, encode=7, links=54, presence=6, options=1)
HUB_CAPS = dict(read=True, send=False, interrupt=False, approve=False, terminal=False, attach=False,
                modes=False, model=False, close=False, rename=False, queue_edit=False, queue_send_now=False,
                rewind=False, rewind_code=False)


def read(path):
    return json.loads(path.read_text(encoding='utf-8'))


def case(operation, row, request, want):
    return {'name': row['name'], 'input': {'operation': operation, 'input': request}, 'expected': want}


def session_cases():
    sessions = read(FIXTURES / 'session-info/cases.json')
    assert sessions['version'] == 1
    for row in sessions['detail']:
        target = {k: row[k] for k in ('machine_id', 'session_id')}
        request = dict(target=target, lookup=row['lookup'], body=row['body'])
        expected = dict(outcome=row['expected'])
        if row['expected'] == 'found_archived':
            expected['row'] = dict(row['body'], **target)
        elif row['expected'] == 'found_unlisted':
            caps = dict(HUB_CAPS, edit_in_place=False, answer_questions=False)
            expected['row'] = dict(row['body'], unlisted=True, can_fork=False, capabilities=caps)
        yield case('detail', row, request, expected)
    # The error fixtures share the same exact key as the first detail case.
    target = {k: sessions['detail'][0][k] for k in ('machine_id', 'session_id')}
    for row in sessions['errors']:
        request = dict(target=target, status=row['status'], body=row['body'])
        expected = dict(outcome=row['expected'], allow_prefix=row['expected'] == 'not_found')
        try:
            code = json.loads(row['body']).get('code')
        except json.JSONDecodeError:
            code = None
        if isinstance(code, str):
            expected['code'] = code
        if 'expected_code' in row:
            assert code == row['expected_code']
        yield case('errors', row, request, expected)
    for row in sessions['server']:
        target = {k: row[k] for k in ('machine_id', 'session_id')}
        request = {k: row[k] for k in ('owner', 'listed', 'raw_body', 'row', 'call_error', 'deleted_ledger') if k in row}
        request['target'] = target
        outcome = row['expected_outcome']
        expected = dict(outcome=outcome)
        for k in ('http_status', 'code'):
            if 'expected_' + k in row:
                expected[k] = row['expected_' + k]
        if outcome == 'passthrough':
            expected['body'] = row['raw_body']
        elif outcome == 'archived_overlay':
            expected['body'] = dict(row['raw_body'], **target, archived=True, title=row['row']['title'])
        elif outcome == 'archived_snapshot':
            # Required proto.Session scalars, including zero time.Time values (session_wire.go).
            zero = '0001-01-01T00:00:00Z'
            expected['body'] = dict(started_by_persona=False, assistant=False, cwd='', state='', seen_at=zero,
                                    state_since=zero, updated_at=zero, pending_interactions=0, manager=row['owner'])
            expected['body'].update(row['row'])
        elif outcome == 'synthesized_unlisted':
            expected['body'] = dict(row['raw_body'], **target, manager=row['owner'], archived=False,
                                    status='offline', state='offline', can_fork=False, capabilities=HUB_CAPS)
        else:
            assert 'code' in expected
        yield case('server', row, request, expected)


def provider_cases():
    doc = read(FIXTURES / 'provider-import-link/cases.json')
    for row in doc['encode']:
        request = {k: row[k] for k in ('provider', 'key') if k in row}
        expected = dict(payload=row['payload'])
        if row['payload'] is not None:
            raw = json.dumps(row['payload'], ensure_ascii=False, separators=(',', ':')).encode()
            assert 'import=' + base64.urlsafe_b64encode(raw).decode().rstrip('=') == row['fragment']
            expected.update(fragment=row['fragment'], fit='full')
        yield case('encode', row, request, expected)
    for row in doc['links']:
        yield case('links', row, dict(text=row['text']), {k: row[k] for k in ('format', 'drafts', 'notes')})


def source_cases():
    for op in ('presence', 'options'):
        doc = read(FIXTURES / f'inbox-sources/{op}.json')
        assert doc['version'] == 1
        for row in doc['cases']:
            if op == 'presence':
                expected = row['expected']
            else:
                choices = row['input']['source_options']
                labels = ['Assistant', 'Scheduled Tasks', 'github']
                assert len(choices) == len(labels)
                expected = [dict(source=c['source'], source_label=c.get('source_label', ''),
                                 name=c.get('name', ''), display_label=label) for c, label in zip(choices, labels)]
            yield case(op, row, row['input'], expected)


def expand():
    names = read(HERE / 'session_provider_inbox_manifest.json')
    assert names.keys() == COUNTS.keys()
    cases = {op: [] for op in names}
    for reader in (session_cases, provider_cases, source_cases):
        for row in reader():
            cases[row['input']['operation']].append(row)
    for op, count in COUNTS.items():
        assert len(names[op]) == len(set(names[op])) == count
        assert [row['name'] for row in cases[op]] == names[op]
    return dict(names=names, cases=cases)


if __name__ == '__main__':
    sys.stdout.buffer.write(json.dumps(expand(), ensure_ascii=False, separators=(',', ':')).encode())
