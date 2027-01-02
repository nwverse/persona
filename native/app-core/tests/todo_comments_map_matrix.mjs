// Inputs only. Do not copy a fixture's answer into either side of a differential.
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

export function matrix() {
  const adapter = fileURLToPath(new URL('todo_comments_map_cases.py', import.meta.url));
  const { cases } = JSON.parse(execFileSync('python3', ['-I', adapter], { encoding: 'utf8' }));
  const rows = Object.fromEntries(Object.entries(cases).map(([key, group]) => [key, group.map(r => r.input.input)]));
  const { outcome, settle, write, read, descriptor, gcj02 } = rows;
  const { op_id } = outcome[0];
  for (const route of ['message', 'answer']) {
    for (const status of [0, 100, 199, 200, 201, 202, 204, 299, 300, 400, 401, 402, 403, 404, 405, 409, 423, 500, 502, 503, 599]) {
      for (const code of [undefined, null, '', 'assistant_offline', 'tasks_contracts_unavailable', 'send_in_doubt',
        'assistant_in_doubt', 'accept_not_taken', 'input_draft', 'conflict', 'ask_stale', 'todo_not_found', 'future']) {
        for (const delivered of [undefined, null, '', 'none', 'pending', 'yes', 'unknown', 'future', ' none ']) {
          outcome.push({ route, op_id, status, code, delivered, recorded: outcome.length % 2 === 0 });
        }
      }
    }
    outcome.push({ route, status: 200, op_id: '' });
    const event = { role: 'manager', manager: 'owner', ref: 'round', delivered: 'yes' };
    const pending = { route, status: 202, op_id, delivered: 'pending' };
    const ctx = { todo_id: 't', manager: 'owner', delivery_ref: 'round', write: pending };
    const ignored = [{ role: 'node' }, { role: 'other' }, { manager: 'other' }, { ref: '' }, { ref: 'other' },
      { delivered: '' }, { delivered: 'pending' }, { delivered: 'unknown' }, { delivered: 'future' }];
    const terminals = ['yes', 'none'].flatMap(delivered => [false, true].map(handed => ({ ...event, delivered, handed })));
    for (const first of [...ignored, ...terminals]) {
      for (const last of [undefined, ...terminals]) {
        const events = [{ ...event, ...first }];
        if (last) events.push(last, last);
        settle.push({ ...ctx, events });
      }
    }
    for (const events of [[], [event], [{ ...event, delivered: 'none' }]]) {
      for (const change of [{ manager: '' }, { delivery_ref: '' }, { todo_id: '' }]) settle.push({ ...ctx, ...change, events });
      for (const delivered of ['yes', 'unknown', 'none', 'pending']) {
        for (const status of [0, 200, 299, 300, 409, 502]) {
          settle.push({ ...ctx, events, write: { ...pending, delivered, status } });
        }
      }
    }
  }

  const notes = ['', '  \n ', '  ask\n\nwhy? ', '> not selected', '﻿ note\u0085 ', 'n'.repeat(3999) + '😀'];
  const scopes = ['staged', 'unstaged', 'uncommitted', 'commit 0123456789abcdef', 'branch since 1a', 'since a3',
    'turn ab..live', 'session ..bc', 'turn ..live', 'session a1', 'commit BAD', 'invalid'];
  for (let i = 0; i < 120; i++) {
    const quoted = `  α\n${'`'.repeat(i % 15)}\n\n> value\n`;
    const note = notes[i % notes.length];
    const comments = [{ quoted, note, code: { file: 'a:b c', from: 4, to: 4 + i % 2, old: i % 3 === 1,
      diff: scopes[i % scopes.length], omitted: i % 5, lang: i % 2 ? 'diff' : undefined } },
    { quoted: 'line\n\n> selection', note },
    { quoted, note, element: { url: 'page', selector: '.main > p', component: i % 2 ? 'Box' : undefined,
      source: i % 3 ? 'a (b):2' : undefined, omitted: i % 4, text: '  one\n two ﻿  three  ' } }];
    write.push({ comments, text: i % 2 ? '  summary\n' : '  \n' });
  }
  for (const text of [' ', '', 'body\n']) write.push({ comments: [], text });
  for (const start of ['', '  ', '   ', '    ', '\t', '﻿\n', ' \n\n ', '  \n    ']) {
    for (const body of ['>', '> plain', '> Comment 0\n> Selected text:\n> > a\n> \n> > note', '>Comment 01\n>   >x',
      '> Comment 1.0', '> Code comment 9\n> File: a:b:1-2\n> ```ts\n> unclosed', '> Code comment 1\n> File: bad',
      '> Element comment 1\n> Element: x', '> Code comment 2\n> File: x:3\n> Truncated: the first 2 of 1 lines',
      '> Element comment 2\n> Page: p\n> Element: x\n> Component: A (B (C))\n> ```\n> x\n> ```', 'text\n> later']) {
      for (const after of ['', '\n\n> plain\n\ngo', '\n\n> Comment 3\n> > a\n\n body', '\n\n> Code comment 1\n> malformed\n\ntext']) {
        read.push({ message: start + body + after });
      }
    }
  }

  const { defaults } = descriptor[0];
  const url = 'https://tiles.example.com/{z}/{x}/{y}.png';
  for (const lang of ['en', 'zh-Hans', 'ja', 'other']) {
    for (const coords of [undefined, '', 'wgs84', 'gcj02', 'GCJ02', 'future']) {
      for (const [min_zoom, max_zoom] of [[0, 0], [3, 0], [0, 22], [22, 22], [1, 23], [12, 3], [-1, 1], [0, -1]]) {
        descriptor.push({ defaults, lang, config: { url, coords, min_zoom, max_zoom } });
      }
    }
    for (const source of [undefined, null, '', '   ', ` \n${url}\t`, 'http://tiles.example.com/{z}/{x}/{y}',
      'https://tiles.example.com/{z}/{x}', 'https://tiles.example.com/{z}/{y}', 'https://tiles.example.com/{x}/{y}',
      'https://tiles.example.com/?z={z}&x={x}&y={y}', `${url}?%zz`, `${url}#%zz`, `${url}/%zz`, `${url}/%EE`,
      `${url}#ok`, `https://{z}.example.com/{x}/{y}`, ...['', ' ', '@a', 'user:pass@b', '[bad]', '[::1]:443',
        '[fe80::1%25en0]', 'host:65536', 'host:0', 'host:a', ':123', 'a:b:c', 'bad host', 'example%2Ecom',
        '%25', '%C3%BC', 'x\n', 'é.example.com'].map(h => `HTTPS://${h}/{x}/{y}/{z}`)]) {
      descriptor.push({ defaults, lang, config: { url: source, attribution: '  local credit  ' } });
    }
  }
  for (const config of [null, { URL: '' }, { URL: url, COORDS: 'future' }, { url, MIN_ZOOM: 22, MAX_ZOOM: 22 },
    { url: null, coords: 'future' }, { url, coords: null }, { url, attribution: null }, { url, attribution: ' \u0085' }]) {
    descriptor.push({ defaults, lang: 'ja', config });
  }
  // Cross both the 56-byte padding boundary and multiple whole compression blocks.
  for (let n = 0; n < 150; ++n) descriptor.push({ defaults, lang: 'en', config: { url: url + 'x'.repeat(n) } });
  rows.read_base = [null, {}, false, { tiles: url }, { tiles: '/api/{x}/{y}' }].map(map_tiles => ({ map_tiles }));
  for (const coords of [undefined, 'wgs84', 'gcj02', '', 'next', 1]) {
    for (const min_zoom of [-1, 0, 1, 22, 23, 1.5, '2', null, 0.9999999999999999, 1.9999999999999998, 3.9999999999999996]) {
      for (const max_zoom of [0, 3, 22, 23, undefined]) {
        rows.read_base.push({ map_tiles: { tiles: '/api/tiles/{z}/{x}/{y}', coords, min_zoom, max_zoom, attribution: '  name  ' } });
      }
    }
  }
  for (let lat = 15; lat <= 57; ++lat) for (let lon = 70; lon <= 140; lon += 2) gcj02.push({ lat, lon });
  for (const [west, south, east, north] of [
    [79.4462, 42.8899, 96.33, 49.2204], [109.6872, 39.3742, 135.0002, 54.1415],
    [73.1246, 29.5297, 124.143255, 42.8899], [82.9684, 26.7186, 97.0352, 29.5297],
    [97.0253, 20.4986, 124.367395, 29.5297], [107.975793, 17.871542, 111.744104, 20.4986],
    [119.3, 21.8, 122.1, 25.4], [101.865234, 20.098899, 106.665039, 22.284305],
    [106.452637, 20.487448, 108.051758, 21.542627], [109.032715, 50.325122, 119.127197, 55.81731],
    [127.456055, 49.557533, 137.022705, 55.81731], [131.266479, 42.569264, 137.022705, 44.892162],
  ]) {
    for (const delta of [-1e-12, 0, 1e-12]) {
      for (const lat of [south, north]) gcj02.push({ lat: lat + delta, lon: (west + east) / 2 });
      for (const lon of [west, east]) gcj02.push({ lat: (south + north) / 2, lon: lon + delta });
    }
  }
  return rows;
}
