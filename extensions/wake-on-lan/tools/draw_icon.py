#!/usr/bin/env python3
"""Draw assets/icon.png: a monitor with a power mark, from flat shapes. Run: python3 tools/draw_icon.py (needs Pillow)."""
import pathlib

from PIL import Image, ImageDraw

SIZE, SCALE = 512, 4
BACK, FRAME, MARK = (30, 41, 82), (236, 242, 255), (255, 190, 92)


def main() -> None:
    image = Image.new("RGBA", (SIZE * SCALE, SIZE * SCALE), (0, 0, 0, 0))
    draw = ImageDraw.Draw(image)

    def box(*values: int) -> list[int]:
        return [v * SCALE for v in values]

    draw.rounded_rectangle(box(0, 0, 511, 511), 112 * SCALE, fill=BACK)
    draw.rounded_rectangle(box(92, 112, 420, 336), 30 * SCALE, outline=FRAME, width=20 * SCALE)
    draw.rectangle(box(236, 336, 276, 384), fill=FRAME)
    draw.rounded_rectangle(box(176, 380, 336, 402), 11 * SCALE, fill=FRAME)
    draw.arc(box(204, 178, 308, 282), -50, 230, fill=MARK, width=18 * SCALE)
    draw.rounded_rectangle(box(247, 160, 265, 232), 9 * SCALE, fill=MARK)
    out = pathlib.Path(__file__).resolve().parent.parent / "assets" / "icon.png"
    image.resize((SIZE, SIZE), Image.LANCZOS).save(out, optimize=True)


if __name__ == "__main__":
    main()
