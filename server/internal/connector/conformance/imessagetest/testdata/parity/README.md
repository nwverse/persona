# iMessage parity goldens

The bundled `server/extensions/imessage` copy has been retired (#51770); standalone top-level `extensions/imessage/` is now the single source of truth for the Messages connector and Darwin reader.

The canonical synthetic Messages fixture and recorded parity goldens live under `extensions/imessage/testdata/`:

- `extensions/imessage/testdata/home` (built by `extensions/imessage/testdata/gen/make.py`)
- `extensions/imessage/testdata/parity/reader/*.json` (replayed by `extensions/imessage/internal/imessage/parity_test.go`)
- `extensions/imessage/testdata/parity/hub/*.json` (replayed by `extensions/imessage/internal/hubconn/*_test.go`)

`server/internal/connector/conformance/imessagetest` validates the host/extension contract against the standalone `extensions/imessage` binary and parity fixtures:

```sh
cd server && go test -count=1 ./internal/connector/conformance/imessagetest/...
```
