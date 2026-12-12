"""Pixel snow piled on the WoWCensus logo, as an SVG overlay the size of the displayed logo.

Reads laragon-php/public/wow2008/logo-wowcensus.png, finds the surfaces snow would rest on
(the frame's upper edges and the tops of the gold letters) on a grid of 4x4 source pixels
(2x2 CSS pixels at the logo's 240x96 size), and writes logo-snow.svg beside it.

    python -B go-site/tools/logo-snow.py
"""
import math
import random
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[2]
SRC = ROOT / "laragon-php/public/wow2008/logo-wowcensus.png"
OUT = SRC.with_name("logo-snow.svg")
CELL = 4          # source pixels per snow pixel
HEADROOM = 6      # snow may rise this many cells above the image's top edge

img = Image.open(SRC).convert("RGBA")
W, H = img.size[0] // CELL, img.size[1] // CELL
px = img.load()


def cell(x, y):
    a = lit = 0
    for dy in range(CELL):
        for dx in range(CELL):
            r, g, b, al = px[x * CELL + dx, y * CELL + dy]
            if al > 128:
                a += 1
                if r >= g >= b and r - b > 40 and 0.3 * r + 0.59 * g + 0.11 * b > 85:
                    lit += 1
    n = CELL * CELL
    return a / n > 0.5, lit / n >= 0.5


solid = [[False] * W for _ in range(H)]
gold = [[False] * W for _ in range(H)]
for y in range(H):
    for x in range(W):
        solid[y][x], gold[y][x] = cell(x, y)


def is_gold(x, y):
    return 0 <= x < W and 0 <= y < H and gold[y][x]


rng = random.Random(1225)
snow = {}  # (x, y) -> "top" | "base"


def pile(x, y, h):
    for k in range(1, h + 1):
        cy = y - k
        if cy < -HEADROOM or is_gold(x, cy):
            return
        snow[(x, cy)] = "base" if k == 1 else "top"


# Frame: the outer silhouette's top edge, where it is not too steep for snow to stay.
tops = [next((y for y in range(H) if solid[y][x]), None) for x in range(W)]
phase = [rng.uniform(0, 6.3) for _ in range(3)]
for x, y in enumerate(tops):
    if y is None:
        continue
    left = tops[x - 1] if x else None
    right = tops[x + 1] if x + 1 < W else None
    if left is None or right is None:
        continue
    slope = max(abs(left - y), abs(right - y))
    if slope > 1:
        continue
    drift = 3.8 + 1.0 * math.sin(x * 0.31 + phase[0]) + 0.6 * math.sin(x * 0.83 + phase[1]) + 0.4 * math.sin(x * 1.9 + phase[2])
    h = 3 if slope else max(2, min(6, round(drift)))
    if slope and (left < y or right < y) and rng.random() < 0.25:
        continue  # the low side of a step keeps a little bare stone
    pile(x, y, h)

# Letters: flat tops of the gold lettering (lit cells with no lit cell in the two rows above).
for y in range(H):
    x = 0
    while x < W:
        if is_gold(x, y) and not is_gold(x, y - 1) and not is_gold(x, y - 2):
            x0 = x
            while x < W and is_gold(x, y) and not is_gold(x, y - 1) and not is_gold(x, y - 2):
                x += 1
            n = x - x0
            if n >= 3:
                for i in range(n):
                    if n >= 5 and i in (0, n - 1) and rng.random() < 0.5:
                        continue
                    edge = min(i, n - 1 - i)
                    h = min(1 + edge, 4 if n >= 7 else 3)
                    if h > 1 and rng.random() < 0.25:
                        h -= 1
                    pile(x0 + i, y, h)
        else:
            x += 1

# A lone column standing above both neighbours looks like a spike: trim it.
for (x, y) in sorted(snow, key=lambda k: k[1]):
    if (x, y) in snow and (x, y + 1) in snow and (x - 1, y) not in snow and (x + 1, y) not in snow:
        del snow[(x, y)]


def path(cells):
    return "".join(f"M{x} {y + HEADROOM}h1v1h-1z" for x, y in sorted(cells))


top = [k for k, v in snow.items() if v == "top"]
base = [k for k, v in snow.items() if v == "base"]
svg = (
    f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H + HEADROOM}" '
    f'width="{W * 2}" height="{(H + HEADROOM) * 2}" shape-rendering="crispEdges">'
    f'<path fill="#bcd4ee" d="{path(base)}"/>'
    f'<path fill="#ffffff" d="{path(top)}"/>'
    f'<path fill="#ffffff" d="{path([(x, y) for x, y in base if (x, y - 1) not in snow])}"/>'
    "</svg>\n"
)
OUT.write_text(svg, encoding="utf-8")
print(f"{OUT.name}: {len(snow)} snow pixels, grid {W}x{H}+{HEADROOM}")
