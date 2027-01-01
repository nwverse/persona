"""Feed invented requests to the hub without editing a Go package or starting a server."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def main():
    tests = Path(__file__).resolve().parent
    root = tests.parents[2]
    package = './internal/assistant/todo/projection'
    with tempfile.TemporaryDirectory(prefix='card-actions-') as tmp:
        requests = Path(tmp) / 'requests.json'
        results = Path(tmp) / 'results.json'
        overlay = Path(tmp) / 'overlay.json'
        requests.write_bytes(sys.stdin.buffer.read())
        overlay.write_text(json.dumps({'Replace': {
            str(root / 'server' / package / 'native_card_actions_test.go'): str(tests / 'card_actions_go_test.go'),
        }}), encoding='utf-8')
        subprocess.run([sys.executable, '../scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', 'test',
                        '-count=1', f'-overlay={overlay}', '-run', '^TestNativeCardActions$', package],
                       cwd=root / 'server', env={**os.environ, 'PERSONA_CARD_REQUESTS': str(requests),
                                                 'PERSONA_CARD_RESULTS': str(results)},
                       stdout=sys.stderr, check=True, timeout=300)
        sys.stdout.buffer.write(results.read_bytes())


if __name__ == '__main__':
    main()
