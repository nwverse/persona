"""Expand the spec's compact directives once for the four independent host clients.

No library under test is loaded. Retained lengths, removed keys, groups and omission
counts come from the checked-in cases, never from evaluating the clipping policy.
"""
import json
import sys
import xml.etree.ElementTree as ET
from pathlib import Path
from urllib.parse import unquote, urlsplit

FIXTURES = Path(__file__).resolve().parents[3] / 'spec/fixtures'


def fixture(file):
    doc = json.loads((FIXTURES / file).read_text(encoding='utf-8'))
    assert doc['version'] == 1
    return doc


def row(name, request, expected):
    return {'name': name, 'input': request, 'expected': expected}


def read_blocks(message):
    # The several-message table pins IDs and group indices. Independently recover all
    # other fields from its well-formed XML, including the intervening non-forward.
    blocks = []
    for node in ET.fromstring('<root>' + message + '</root>'):
        assert node.tag == 'persona-context'
        block = {key: node.attrib.pop(key) for key in ('kind', 'title', 'url', 'msg')}
        block.update(attributes=node.attrib, text=node.text.strip())
        if block['kind'] == 'forward':
            link = urlsplit(block['url'])
            assert link.scheme == 'persona' and link.netloc == 'session'
            machine, session = link.path.strip('/').split('/')
            block['origin'] = {'machine': machine, 'session': session, 'item': unquote(link.query[3:])}
        blocks.append(block)
    return blocks


def forwards():
    single = fixture('forward/cases.json')['cases']
    for case in single:
        if 'block' in case:
            yield row(case['name'], {'operation': 'write', 'blocks': [case['block']]}, case['xml'])
        else:
            block = case['expected'].copy()
            rest = block.pop('rest')
            yield row(case['name'], {'operation': 'read', 'message': case['message']},
                      {'blocks': [block], 'groups': [[0]], 'rest': rest})
    several = fixture('forward/several.json')
    budget = several['budget']
    assert (budget['each'], budget['total'], budget['most']) == (20000, 60000, 30)
    for case in budget['cases']:
        count = case['count']
        yield row(f'budget:{count}', {'operation': 'budget', 'count': count}, case['limit'])
    for case in several['write']:
        # Supply reverse pick order so merely echoing the selection cannot pass.
        yield row('write:' + case['name'], {'operation': 'write', 'blocks': case['blocks'][::-1],
                  'chat_order': [b['msg'] for b in case['blocks']], 'note': case['note']}, case['message'])
    for case in several['read']:
        blocks = read_blocks(case['message'])
        assert [b['msg'] for b in blocks] == case['msgs']
        yield row('read:' + case['name'], {'operation': 'read', 'message': case['message']},
                  {'blocks': blocks, 'groups': case['groups'], 'rest': case['rest']})
    for case in single:
        if 'expected' in case:
            expected = case['expected']
            yield row('url:' + case['name'], {'operation': 'url', **expected['origin']}, expected['url'])


def times():
    for case in fixture('time-rule/cases.json')['cases']:
        request = case['input'].copy()
        # Only these offsets are asserted by the fixture. Web, JVM and ArkTS also use
        # their own IANA calendars. Never silently guess a future case's viewing zone.
        assert request.pop('time_zone') == 'Asia/Shanghai'
        assert all(request[key].endswith('+08:00') for key in ('at', 'now'))
        request['calendar'] = {'source': 'timestamps'}
        yield row(case['name'], request, case['expected'])


def compact(value, go=False):
    text = json.dumps(value, ensure_ascii=False, separators=(',', ':'), sort_keys=go)
    return text.replace('\u2028', '\\u2028').replace('\u2029', '\\u2029') if go else text


def expand(v, index=0):
    if isinstance(v, list):
        return [expand(child, index) for child in v]
    if not isinstance(v, dict):
        return v
    if '$repeat' in v:
        return [expand(v['value'], i) for i in range(v['$repeat'])]
    if '$index' in v:
        return str(index).zfill(v['$index'])
    if '$string' in v:
        return v['$string'] * v['count']
    if '$fields' in v:
        fields = expand(v.get('base', {}), index)
        fields.update({v['key'] + str(i).zfill(v['pad']): expand(v['value'], i) for i in range(v['$fields'])})
        return fields
    if '$single_field' in v:
        return {expand(v['$single_field'], index): expand(v['value'], index)}
    if '$keyed_fields' in v:
        return {key + v['suffix'] * v['count']: expand(v['value'], i) for i, key in enumerate(v['$keyed_fields'])}
    if '$pad_object_to' in v:
        obj = expand(v['value'], index)
        assert 'pad' not in obj
        obj['pad'] = ''
        obj['pad'] = 'x' * (v['$pad_object_to'] - len(compact(obj).encode()))
        assert len(compact(obj).encode()) == v['$pad_object_to']
        return obj
    assert not any(k.startswith('$') for k in v)
    return {k: expand(value, index) for k, value in v.items()}


def prefix(obj, count):
    keep = set(sorted(obj)[:count])
    return {k: v for k, v in obj.items() if k in keep}


def cut(bytes_):
    return f'\n…（已截断，共 {bytes_} 字节）'  # i18n-ignore: exact wire note


def retained(obj, expected, mode, size):
    def field(key):
        return expected.get(mode + '_' + key, expected.get(key))

    check = expected['check']
    n = field('remaining')
    if check == 'unchanged':
        assert not expected['marker']
        return obj
    assert expected['marker']
    arrays = {'object_array': 'edits', 'todo_array': 'todos', 'question_array': 'questions',
              'short_values': 'values', 'one_byte_over': 'values', 'mixed_strings': 'values',
              'marker_collision': 'values', 'marker_collision_base': 'values'}
    if check in arrays:
        key = arrays[check]
        obj[key] = obj[key][:n]
        if check == 'mixed_strings':
            obj['long'] = obj['long'][:256] + cut(6000)
    elif check == 'nested_arrays':
        obj['outer'] = [r[:expected['inner'][0]] for r in obj['outer'][:n]]
    elif check == 'two_arrays':
        for key in ('a', 'b'):
            obj[key] = obj[key][:expected[key + '_remaining']]
    elif check == 'wide_object':
        obj.update(values=[], wide=prefix(obj['wide'], n))
    elif check == 'nested_empty':
        obj['a'].update(small=[], wide=prefix(obj['a']['wide'], n))
    elif check in ('root_wide', 'unsorted_root'):
        obj = prefix(obj, n)
        assert not set(obj).intersection(expected.get('absent', []))
    elif check in ('integer_keys', 'unicode_keys'):
        obj['rows'] = prefix(obj['rows'], n)
        if check == 'integer_keys':
            assert max(obj['rows']) == expected['last_key']
        else:
            assert set(k[0] for k in obj['rows']) == set(expected['present'])
    elif check == 'single_long_key':
        obj = {}
    else:
        raise ValueError(check)
    marker = expected.get('marker_key', 'zz_persona_clipped')
    assert marker not in obj
    obj[marker] = {'note': f"Omitted {expected['array_items']} array items and {field('object_fields')} object fields." + cut(size)}
    return obj


def clips(mode):
    for case in fixture('input-clip/cases.json')['cases']:
        obj = expand(case['input'])
        e = case['expected']
        raw = compact(obj, mode == 'go')
        size = len(raw.encode())
        assert size == e.get(mode + '_input_bytes', e['input_bytes']), case['name']
        want = compact(retained(obj, e, mode, size), mode == 'go')
        assert len(want.encode()) == e.get(mode + '_output_bytes', e.get('output_bytes')) <= 24576, case['name']
        yield row(case['name'], {'encoding': mode, 'json': raw}, want)


if __name__ == '__main__':
    cases = {'forward': list(forwards()), 'time_rule': list(times()), 'go': list(clips('go')), 'sdk': list(clips('sdk'))}
    sys.stdout.buffer.write(compact(cases).encode())
