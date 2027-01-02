"""Expand the ordered contract names for Rust, C, JNI and ArkTS. Never call a projection."""
import json
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parents[2] / 'spec/fixtures'
COUNTS = dict(outcome=24, settle=3, write=8, read=6, descriptor=9, gcj02=11)
# Policy inputs from extmgr/map_tiles.go and the three extmgr-map_tiles catalogs,
# not from the expected descriptor. A native caller never selects a vendor.
DEFAULTS = {
    'url': 'https://webrd01.is.autonavi.com/appmaptile?lang=zh_cn&size=1&scale=1&style=8&x={x}&y={y}&z={z}',
    'en': '© AMap', 'ja': '© AMap', 'zh-Hans': '© 高德地图',
}


def fixture(path):
    doc = json.loads((FIXTURES / path).read_text(encoding='utf-8'))
    assert doc['version'] == 1
    return doc


def expand():
    names = json.loads((HERE / 'todo_comments_map_manifest.json').read_text(encoding='utf-8'))
    assert names.keys() == COUNTS.keys()
    cases = {key: [] for key in names}

    def add(op, row, request, expected):
        cases[op].append({'name': row['name'], 'input': {'operation': op, 'input': request}, 'expected': expected})

    # As in hub.TestTodoWriteOutcomeFixtures: only the manager's reply (not the
    # scene, hub state or receipt) crosses the projection boundary.
    writes = fixture('todo-writes/outcomes.json')
    for i, row in enumerate(writes['cases']):
        op_id = f'ABCDEF00-0000-4000-8000-{i:012x}'
        reply = row['expected']
        request = {k: reply[k] for k in ('status', 'code', 'delivered', 'recorded') if k in reply}
        request.update(route=row['input']['route'], op_id=op_id)
        add('outcome', row, request, dict(op_id=op_id.lower(), state=reply['state'], receipt=reply['receipt'], retention='keep'))
    for i, row in enumerate(writes['settlements']):
        op_id = f'00000000-0000-4000-8000-{i + 100:012x}'
        write = dict(route='answer', op_id=op_id, status=200, delivered='pending')
        event = dict(role='manager', manager='owner', ref='round', **row['input'])
        # Neither a duplicate nor a later contradictory notification may override the first result.
        events = [event, event, dict(event, delivered='none', handed=False), dict(event, delivered='yes')]
        request = dict(write=write, todo_id='t', manager='owner', delivery_ref='round', events=events)
        add('settle', row, request, dict(row['expected'], op_id=op_id, retention='keep', settled_at=0))
    for row in fixture('comments/cases.json')['cases']:
        add('write' if 'comments' in row['input'] else 'read', row, row['input'], row['expected'])
    for row in fixture('map-tiles/descriptors.json')['cases']:
        add('descriptor', row, dict(row['input'], defaults=DEFAULTS), row['expected'])
    for row in fixture('map-tiles/gcj02.json')['cases']:
        add('gcj02', row, row['input'], row['expected'])
    for op, count in COUNTS.items():
        assert len(names[op]) == len(set(names[op])) == count
        assert [row['name'] for row in cases[op]] == names[op]
    return dict(names=names, cases=cases)


if __name__ == '__main__':
    sys.stdout.buffer.write(json.dumps(expand(), ensure_ascii=False, separators=(',', ':')).encode())
