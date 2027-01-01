"""Decode one synthetic look-colors PNG on the test host, never in the library.

These fixtures are 16x16 straight RGBA8 with one IDAT and unfiltered rows. Fail
closed on a change of encoding rather than treating filter bytes as channels.
"""

import struct
import sys
import zlib
from pathlib import Path


def rgba(png):
    if not png.startswith(b"\x89PNG\r\n\x1a\n"):
        raise ValueError("not a PNG")
    offset = 8
    chunks = {}
    for kind in (b"IHDR", b"IDAT", b"IEND"):
        size, name = struct.unpack_from(">I4s", png, offset)
        end = offset + 8 + size
        checksum, = struct.unpack_from(">I", png, end)
        if name != kind or zlib.crc32(png[offset + 4:end]) != checksum:
            raise ValueError(f"invalid {kind!r} chunk")
        chunks[kind] = png[offset + 8:end]
        offset = end + 4
    if offset != len(png) or chunks[b"IEND"] or chunks[b"IHDR"] != struct.pack(">IIBBBBB", 16, 16, 8, 6, 0, 0, 0):
        raise ValueError("expected a complete 16x16 RGBA8 PNG")
    stream = zlib.decompressobj()
    rows = stream.decompress(chunks[b"IDAT"], 16 * 65 + 1)
    if not stream.eof or stream.unused_data or len(rows) != 16 * 65 or any(rows[::65]):
        raise ValueError("expected exactly 16 unfiltered RGBA8 rows")
    return b"".join(rows[i + 1:i + 65] for i in range(0, len(rows), 65))


if __name__ == "__main__":
    sys.stdout.buffer.write(rgba(Path(sys.argv[1]).read_bytes()))
