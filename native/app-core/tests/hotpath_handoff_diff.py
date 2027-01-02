"""Byte differential additions for the six readers in #53494. No production inputs or captured answers."""
import json
import os
from pathlib import Path
import random
import struct
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
SEED = 53494


def generated(src):
    rng = random.Random(SEED)
    pick = rng.choice
    texts = ['', ' ', '\r', '\x00', '\ufeff', '\x85', 'Kſ', 'a\u0301', 'Σ', 'ß', '🦀', 'x\\"', '<&>', 'a\u2028b']
    root = src['ROOT']
    for i in range(4096):
        text = ''.join(rng.choices(texts, k=i % 8))
        if i % 3 == 0:
            item = src['lookup']('parse_href', href=root + pick(['', 'T/', 's/']) + text + pick(['+', '%20', '%', '']))
        elif i % 3 == 1:
            item = src['lookup']('client_wire', queries=[root + text, text, 'id', text, root + 'id'],
                                 supports_sourceless_uri=bool(i % 2))
        else:
            item = src['lookup']('provider_wire', prefixes=['a', text, 'K', 'S'], target_source=pick(texts),
                                 query=pick(['@', root, 'name:', '']) + text)
        yield 'people_lookup_bounds', item
        fields = [('background', True), ('error', pick(['', ' ', text])), ('needs_user', False),
                  ('owner_action', bool(i % 5 == 0)), ('note', text)]
        rng.shuffle(fields)
        yield 'main_chat_background', src['evidence'](i, reply_text=text, task_review_verdict=pick(['accepted', '']),
                                                      task_review_receipt=json.dumps(dict(fields)),
                                                      legacy_fold_tool_names=rng.choices(texts, k=i % 11),
                                                      unrecovered_error='none')
        snap = src['catalog'](i)
        snap['before'] = rng.choices(snap['before'] + [src['setting'](0, text)], k=i % 12)
        snap['request_changes'] = rng.choices(snap['request_changes'] + [src['setting'](1, text)], k=i % 4)
        yield 'onboard_presets', snap
        host = pick(['login.live.com', 'example.org', 'x.okta.com.', '[::1]', 'é.example.org', 'okta.com.invalid'])
        url = pick(['http', 'HTTPS']) + '://' + host + pick([':443', '', ':0', ':65536']) + '/' + text
        yield 'preview_handoff', (src['navigation'](url) if i % 2 else
                                  src['navigation'](pick(['slack:', 'SLACK:', 'other:', 'https:']) + text, url, i % 4 == 0))
        page = src['history'](1 + i % 8)
        for plan in page['plans']:
            plan['tasks'][0].update(title=text, todo_write_seq=i % 3, permission_deferred=pick([False] * 9 + [True]))
        links = page['todos'][0]['agents']
        for link in links:
            link.update(linked_at=pick([None, link['linked_at'], 'invalid', src['at'](120)]),
                        released_at=pick([None, '', src['at'](121)]), source=pick(['', None, 'spawned']))
        rng.shuffle(links)
        yield 'plan_continuation', page
        fleet = src['fleet'](1 + i % 16, i % 2)
        for card in fleet['interactions']:
            card.update(id=card['id'] + text, kind=pick(['future' + text, 'permission', 'question']),
                        answer_delivery=pick(['', 'queued', 'input_draft', 'new', None]))
        rng.shuffle(fleet['interactions'])
        yield 'persona_cards', fleet


def mutations(src, suites, encode):
    for name in src['COUNTS']:
        raw = encode(suites[name][0]['input'])
        for n in (524287, 524288, 524289):
            yield name, raw[:-1] + b' ' * (n - len(raw)) + b'}'
        for pos in range(0, len(raw), max(len(raw) // 48, 1)):
            yield name, raw[:pos] + b'!' + raw[pos + 1:]
        for row in suites[name]:
            yield name, encode(row['input']).replace(b'_', b'\\u005f')
    root = src['ROOT']
    for byte in range(256):
        code = f'%{byte:02X}'
        yield 'people_lookup_bounds', src['lookup']('parse_href', href=root + 'x' + code + 'y')
        for origin in [f'https://{code}.example.org/', f'https://login.live.com/{code}', f'https://[::1%25{code}]/']:
            yield 'preview_handoff', src['navigation'](origin)
            yield 'preview_handoff', src['navigation']('slack://open', origin, True)
    for n in (0, 1, 31, 32, 33, 107, 108, 109, 110, 111, 112, 127, 128, 129, 1535, 1536, 1537):
        for unit in ('x', 'é', '🦀', '%20', '%F0%9F%A6%80', '\ufeff', '\x85'):
            for prefix in ('', 'A/', 'team/', 'x' * n + '/'):
                yield 'people_lookup_bounds', src['lookup']('parse_href', href=root + prefix + unit * n)
            yield 'people_lookup_bounds', src['lookup']('provider_wire', prefixes=['bad/', unit * n], query=root + 'id')
            yield 'people_lookup_bounds', src['lookup']('client_wire', queries=[unit * n, root + unit * n] * 3)
    for field in ('background', 'owner_action', 'needſ_user', 'NEEDS_START', 'error', 'message', 'verdict', 'extra'):
        for token in ('null', '1e400', 'true', 'false', '"open"', '"\\ud800"', '"needs_user"', '{"a":true}', '[0]'):
            for suffix in ('', ',"background":false', f',"{field}":null', ',"needs_user":true', ' trailing'):
                receipt = '{"background":true,"' + field + '":' + token + suffix + '}'
                for key in ('ask_escalate_receipt', 'task_plan_receipt', 'task_review_receipt'):
                    yield 'main_chat_background', src['evidence'](0, **{key: receipt}, task_review_verdict=(
                        'accepted' if key == 'task_review_receipt' else ''))
    for n in (2, 3, 4, 9, 10, 11, 32, 64, 1024):
        yield 'main_chat_background', src['evidence'](1, legacy_fold_tool_names=['ok'] * n, unrecovered_error='none')
        for enabled in (False, True):
            for field in ('request_changes', 'before'):
                for last in [src['setting'](1, 'off'), src['setting'](1, ''), [], {'key': 'extra', 'value': {}}]:
                    yield 'onboard_presets', dict(preset='daily', enabled=enabled,
                                                 **{field: [src['setting'](1, 'all')] * n + [last]})
    for n in (8191, 8192, 8193):
        for prefix in ('https://login.live.com/', 'https://login.live.com./', 'https://example.org/'):
            url = prefix.ljust(n, 'x')
            yield 'preview_handoff', src['navigation'](url)
            yield 'preview_handoff', src['navigation']('SLACK:payload', url)
    # Hit the work-product bound and the independent repeated-output budget from either side.
    for n in (2046, 2047, 2048):
        yield 'plan_continuation', src['page']([src['plan'](0, [{}] * 2048)], [dict(id='t', agents=[dict(session_id='s')] * n)])
    for n in (478, 479, 480):
        yield 'plan_continuation', src['page']([src['plan'](0, [dict(todo_id='t')] * 1024)],
                                               [dict(id='t', agents=[dict(session_id='s' * n)])])
    for ms in (0, 1, 119999, 120000, 120001):
        for frac in (0, 1, 999999):
            time = src['at'](ms // 1000)[:-1] + f'.{ms % 1000:03}{frac:06}Z'
            for field in ('continues', 'reuse_todo', 'todo_id', 'reserved_todo_id'):
                for conv in ('main', 'other'):
                    plans = [src['plan'](0, [{field: 't'}]), src['plan'](121, [dict(todo_id='t')], conv)]
                    yield 'plan_continuation', src['page'](plans, [dict(id='t', agents=[
                        dict(session_id='second', linked_at=time), dict(session_id='first', linked_at=src['at'](0))])])
    for field in ('id', 'session_id', 'machine_id', 'answer_delivery', 'mirror_of', 'unknown', 'kind'):
        for value in [b'null', b'{}', b'[]', b'1e400', b'""', b'"\\ud800"', b'"queued"', b'" "', b'false']:
            for extra in [b'', b',"' + field.encode() + b'":"x"']:
                yield 'persona_cards', (b'{"sessions":[],"interactions":[{"id":"x","kind":"question","'
                                        + field.encode() + b'":' + value + extra + b'}]}')


def check_load(batch, got):
    if batch == 'people_lookup_bounds.client1024':
        assert got['wire_queries'] == [f'user-{i}' for i in range(512)]
    elif batch == 'people_lookup_bounds.providers128':
        assert got['ok'] and got['wire_query'].startswith('persona://person/team63/')
    elif batch == 'people_lookup_bounds.href256':
        assert got['query'].endswith(' é')
    elif batch in ('main_chat_background.receipts128', 'main_chat_background.metadata512', 'main_chat_background.reply128k'):
        assert got == 'patrol'
    elif batch == 'onboard_presets.before1024':
        assert len(got['changes']) == 3 and got['changes'][0]['before']['text'] == 'prefer-new'
    elif batch == 'onboard_presets.escaped':
        assert got['changes'][0]['before']['text'] == '<&>\n"\u2028🦀' * 1024
    elif batch in ('preview_handoff.blocked256', 'preview_handoff.payload128k', 'preview_handoff.pages256'):
        assert got['handoff_eligible'] and got['handoff_url'].startswith('https://')
    elif batch == 'plan_continuation.history256':
        assert len(got) == 192 and all([c['agent'] for c in line] == ['s' + k[1:]] for k, line in got.items())
    elif batch == 'plan_continuation.wave1024':
        assert [c['agent'] for c in got['p0']] == [f's{i}' for i in reversed(range(121))]
    elif batch == 'plan_continuation.retry512':
        assert [c['state'] for c in got['p0']] == ['starting'] * 256 + ['missing'] * 256
    elif batch == 'plan_continuation.replacement256':
        assert [c['state'] for c in got['p0']] == ['starting'] * 256
    elif batch in ('persona_cards.mixed512', 'persona_cards.muted512'):
        assert got['card_ids'] == [f'ix{i}' for i in range(512) if (i % 3 != 2 or i % 5 == 0)
                                   and all(i % j for j in (7, 11, 13, 17, 19)) and (i % 2 or batch.endswith('mixed512'))]
    elif batch == 'persona_cards.owner1024':
        assert got['card_ids'] == [f'ix{i}' for i in range(1024)]


def references(host):
    """Run the existing offline Go/Web assertions, then replay their exact synthetic requests (not re-encoded)."""
    with tempfile.TemporaryDirectory() as folder:
        proxy = Path(folder) / 'capture'
        proxy.write_text('#!/bin/bash\nset -eo pipefail\ntee -- "$FRAMES" | "$HOST_REPLAY"\n')
        proxy.chmod(0o700)
        for suite in ('lookup_background_presets', 'handoff'):
            frames = Path(folder) / (suite + '.bin')
            env = dict(os.environ, PERSONA_CORE_HOST_REPLAY=str(proxy), HOST_REPLAY=str(host), FRAMES=str(frames))
            subprocess.run(['node', '--test', HERE / f'{suite}_differential.mjs'], env=env, check=True, timeout=900)
            with frames.open('rb') as stream:
                while prefix := stream.read(4):
                    length, = struct.unpack('<I', prefix)
                    frame = stream.read(length)
                    assert len(frame) == length and frame.startswith(b'\x0c{"kind":"') and frame.endswith(b'}')
                    kind, sep, raw = frame[len(b'\x0c{"kind":"'):-1].partition(b'","input":')
                    assert sep and raw
                    yield kind.decode('ascii'), raw, None
