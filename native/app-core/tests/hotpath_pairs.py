"""Run the prebuilt Linux hot paths once, or pool untrimmed runs in A/B pairs (#53223, #53352, #53494).

Use the projection batch procedure in native/app-core/README.md. The six additional readers
bring the totals to 666 warm and 120 first-use rows. Keep raw A1 B1 ... A6 B6 files in pair
order for summary, alternating execution order and using one idle CPU for all subprocesses.
"""
import argparse
import csv
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys


def run(target, cpu):
    target = target.resolve()
    lib = target / 'release'
    binaries = (target / 'binaries').read_text().splitlines()
    assert len(set(binaries)) == len(binaries) == 4 and 'persona_core_runtime' in binaries[-1]
    env = dict(os.environ, PERSONA_BENCH_RAW='1')
    env.pop('PERSONA_BENCH_COLD', None)
    for binary in binaries:
        assert Path(binary).resolve().parent == lib / 'deps'
        flags = ['--ignored', '--nocapture', '--test-threads=1']
        if binary != binaries[-1]:
            for mode in ('time', 'count'):
                subprocess.run(['taskset', '-c', cpu, binary, 'batch_hotpaths', 'reader_hotpaths', *flags],
                               env=dict(env, PERSONA_BENCH_COLD=mode), check=True)
        subprocess.run(['taskset', '-c', cpu, binary, 'hotpaths', *flags], env=env, check=True)
    for exe, corpus in [('projections', 'projections.tsv'), ('c11', 'readers.tsv')]:
        for mode in ('time', 'count'):
            binary = lib / f'{exe}-{mode}'
            linked = subprocess.check_output(['ldd', binary], text=True)
            if f'libpersona_core.so => {lib}/libpersona_core.so ' not in linked:
                raise ValueError('unexpected C library path')
            with (lib / corpus).open('rb') as requests:
                subprocess.run(['taskset', '-c', cpu, binary], stdin=requests, check=True)


def read(path):
    times, allocations = {}, {}
    for line in path.read_text().splitlines():
        if not line.startswith(('raw_ns,', 'alloc,', 'cold_ns,', 'cold_alloc,')):
            continue
        kind, key, value = line.split(',', 2)
        if kind.startswith('cold_'):
            key = 'first.' + key
        if kind.endswith('_ns'):
            assert key not in times, key
            times[key] = [int(value)] if kind == 'cold_ns' else json.loads(value)
        else:
            assert key not in allocations, key
            allocations[key] = tuple(map(int, ('1,' + value if kind == 'cold_alloc' else value).split(',')))
    assert times.keys() == allocations.keys(), path
    # Preserve all previous controls. Require each new batch and first use on every host.
    hosts = ('rust', 'ffi_codec', 'ohos_codec', 'c11')
    batches = {}
    for script in ('hotpath_decisions.py', 'hotpath_handoffs.py'):
        batches.update(runpy.run_path(str(Path(__file__).with_name(script)))['BATCHES'])
    expected = {f'{host}.{domain}.{name}' for host in hosts for domain, names in batches.items() for name in names}
    expected.update(f'first.{host}.{domain}' for host in hosts for domain in batches)
    assert expected <= times.keys() and len(times) == 430 + 72 + len(expected), path
    for key, samples in times.items():
        n = 1000
        if key.startswith('first.'):
            n = 1
        elif key == 'storage.backlog32':
            n = 24
        elif key in ('markdown.prefix', 'stream.split', 'stream.repair', 'stream.split+tail'):
            n = 5152
        assert len(samples) == allocations[key][0] == n, (path, key, len(samples))
    return times, allocations


def percentile(ns, p):
    return sorted(ns)[(len(ns) * p - 1) // 100]


def summarize(paths):
    assert len(set(p.resolve() for p in paths)) == len(paths) >= 12 and len(paths) % 2 == 0
    # Arguments are A1 B1 A2 B2 ... (pair membership, not execution order).
    a, b = ([read(f) for f in paths[offset::2]] for offset in (0, 1))
    keys = a[0][0].keys()
    assert all(times.keys() == keys for times, _ in a + b)
    out = csv.writer(sys.stdout)
    out.writerow(['case', 'n', 'p50_a', 'p50_b', 'p95_a', 'p95_b', 'calls_a', 'calls_b',
                  'bytes_a', 'bytes_b', 'p50_wins', 'p50_ties', 'p95_wins', 'p95_ties'])
    for key in sorted(keys):
        samples = [[v for t, _ in runs for v in t[key]] for runs in (a, b)]
        n = len(samples[0])
        quantiles = [percentile(ns, p) for p in (50, 95) for ns in samples]
        means = [sum(alloc[key][k] for _, alloc in runs) / n for k in (1, 2) for runs in (a, b)]
        pairs = []
        for p in (50, 95):
            diffs = [percentile(y[key], p) - percentile(x[key], p) for (x, _), (y, _) in zip(a, b, strict=True)]
            pairs.extend([sum(v < 0 for v in diffs), diffs.count(0)])
        out.writerow([key, n, *quantiles, *means, *pairs])


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    one = commands.add_parser('run')
    one.add_argument('target', type=Path, help='trusted CARGO_TARGET_DIR with binaries list and C11 clients')
    one.add_argument('cpu', type=int)
    summary = commands.add_parser('summary')
    summary.add_argument('runs', type=Path, nargs='+', help='A1 B1 A2 B2 ...')
    args = parser.parse_args()
    if args.command == 'run':
        run(args.target, str(args.cpu))
    else:
        summarize(args.runs)
