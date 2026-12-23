#!/usr/bin/env python3
"""Builds every logo, mascot and icon file from the geometry below.

Usage: brand/build.py path/to/CommitMono-700-Regular.otf path/to/CommitMono-400-Regular.otf
Needs: pip install fonttools skia-pathops pillow, and rsvg-convert on PATH.
Font:  https://github.com/eigilnikolajsen/commit-mono/releases (SIL OFL 1.1)

The React copy of the same shapes is web/src/brand/shapes.ts, written by this script.
"""
import io
import json
import os
import subprocess
import sys
from pathlib import Path

import pathops
from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.pens.transformPen import TransformPen
from fontTools.svgLib.path import parse_path
from fontTools.ttLib import TTFont
from PIL import Image

INK, PAPER = "#0a0a0a", "#fafafa"
BRAND = Path(__file__).resolve().parent
PUBLIC = BRAND.parent / "web/public"
REACT = BRAND.parent / "web/src/brand"
NS = 'xmlns="http://www.w3.org/2000/svg"'


# Shapes. Everything is drawn on a 64 unit grid with two stroke weights: THIN and GRIP.
THIN, GRIP = 5, 8


def num(v):
    return f"{v:.2f}".rstrip("0").rstrip(".")


def disc(x, y, r):
    return f"M{num(x - r)} {num(y)}a{r} {r} 0 1 0 {2 * r} 0a{r} {r} 0 1 0-{2 * r} 0z"


def fill(d):
    return {"d": d}


def line(d, w, cap="round"):
    return {"d": d, "w": w, "cap": cap}


FEET = fill("M13 60a5 5 0 0 1 5-5v-5h7v10zM30 60a5 5 0 0 1 5-5v-5h7v10z")
TAIL = [line("M40 22L50 12", THIN, "butt"), line("M50 12L57 5", GRIP)]


def body(lx=24, ly=32, r=14, cx=27):
    return fill(disc(cx, 35, 22) + disc(lx, ly, r))


def pupil(x, y):
    return fill(disc(x, y, 8) + disc(x - 3, y - 3, 2.5))


# Each mood is a dict of named parts. Even-odd fill, so the glass is a real hole.
MOODS = {
    "idle": {"tail": TAIL, "feet": [FEET], "body": [body()], "pupil": [pupil(21, 31)]},
    "searching": {
        "tail": [line("M44 36H52", THIN, "butt"), line("M53 36H60", GRIP)],
        "feet": [fill("M10 60a5 5 0 0 1 5-5v-1h7v6zM27 60a5 5 0 0 1 5-5v-5h7v10z")],
        "body": [body(21, 38, cx=24)],
        "pupil": [pupil(15, 40)],
    },
    "alert": {
        "tail": [line("M41 21L47 11.4", THIN, "butt"), line("M47 11.4L50 6", GRIP)],
        "feet": [FEET],
        "body": [body(24, 32, 15)],
        "pupil": [fill(disc(24, 32, 5))],
        "ticks": [line("M8.5 13L3.5 8", THIN), line("M18 8.5L16 3", THIN)],
    },
    "happy": {
        "tail": [line("M41 23L51 15.5", THIN, "butt"), line("M51 15.5L59 9.5", GRIP)],
        "feet": [FEET],
        "body": [body()],
        "eye": [line("M17 34.5a7 7 0 0 1 14 0", THIN)],
    },
    "asleep": {
        "tail": [line("M42 56H53", THIN, "butt"), line("M52 56H59", GRIP)],
        "body": [fill("M4 39a23 22 0 0 1 46 0v7a14 14 0 0 1-14 14H18A14 14 0 0 1 4 46z")],
        "eye": [line("M13 40a11 11 0 0 0 20 0", THIN)],
        "z": [line("M51 9h8l-8 10h8", THIN)],
    },
}
# The mark is Loupe reduced to what survives at 16 px: 4 units are one pixel there.
MARK = {
    "tail": [line("M44 20L58 6", GRIP)],
    "feet": [fill("M12 64v-4a4 4 0 0 1 4-4h8v8zM32 64v-4a4 4 0 0 1 4-4h8v8z")],
    "body": [fill(disc(28, 36, 24) + disc(24, 32, 16))],
    "pupil": [fill(disc(20, 32, 8))],
}


def outline(parts):
    """Unions all parts into one path without strokes or overlaps."""
    whole, cut = pathops.Path(), pathops.Path()
    for name, shapes in parts.items():
        for s in shapes:
            p = pathops.Path(fillType=pathops.FillType.EVEN_ODD)
            parse_path(s["d"], p.getPen(glyphSet=None))
            if "w" in s:
                cap = pathops.LineCap.ROUND_CAP if s["cap"] == "round" else pathops.LineCap.BUTT_CAP
                p.fillType = pathops.FillType.WINDING
                p.stroke(s["w"], cap, pathops.LineJoin.ROUND_JOIN, 4)
                p.convertConicsToQuads(0.01)
            p.simplify(fix_winding=True)
            # The closed eye of a sleeping Loupe is cut out of the body.
            if name == "eye" and "z" in parts:
                cut = pathops.op(cut, p, pathops.PathOp.UNION, fix_winding=True)
            else:
                whole = pathops.op(whole, p, pathops.PathOp.UNION, fix_winding=True)
    out = pathops.op(whole, cut, pathops.PathOp.DIFFERENCE, fix_winding=True)
    pen = SVGPathPen(None, ntos=num)
    out.draw(pen)
    return pen.getCommands()


# Files.
def svg(w, h, inner, attrs="", title="", box=None):
    label = f' role="img" aria-label="{title}"' if title else ""
    return f'<svg {NS} width="{num(w)}" height="{num(h)}" viewBox="{box or f"0 0 {num(w)} {num(h)}"}"{label}{attrs}>{inner}</svg>\n'


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


def png(source, size, opaque=False):
    data = subprocess.run(["rsvg-convert", "-w", str(size)], input=source.encode(), stdout=subprocess.PIPE, check=True).stdout
    img = Image.open(io.BytesIO(data))
    return img.convert("RGB") if opaque else img.convert("RGBA")


class Type:
    def __init__(self, path):
        self.font = TTFont(path)
        self.glyphs, self.cmap = self.font.getGlyphSet(), self.font.getBestCmap()

    def path(self, text, x, y, size, advance=0.6):
        """Text as path data. Commit Mono is monospaced, so the advance is fixed."""
        pen = SVGPathPen(self.glyphs, ntos=num)
        k = size / 1000
        for i, c in enumerate(text):
            self.glyphs[self.cmap[ord(c)]].draw(TransformPen(pen, (k, 0, 0, -k, x + i * advance * size, y)))
        return pen.getCommands()


def main(bold_path, regular_path):
    bold, regular = Type(bold_path), Type(regular_path)
    loupe = {m: outline(p) for m, p in MOODS.items()}
    mark = outline(MARK)
    # l is as tall as the tail, letters stand on the same ground as the feet.
    word_size, word_advance = 84, 0.57
    word = bold.path("lens", -5.5, 62.2, word_size, word_advance)
    word_w = 181.5

    write(BRAND / "mark.svg", svg(64, 64, f'<path d="{mark}"/>', ' fill="currentColor"', "Lens"))
    logo = f'<path d="{mark}"/><path transform="translate(75 1.8)" d="{word}"/>'
    logo_w = 75 + word_w
    write(BRAND / "logo.svg", svg(logo_w - 4, 66, logo, ' fill="currentColor"', "Lens", f"4 0 {num(logo_w - 4)} 66"))
    for mood, d in loupe.items():
        art = svg(64, 64, f'<path d="{d}"/>', ' fill="currentColor"', f"Loupe, {mood}")
        write(BRAND / f"loupe-{mood}.svg", art)
        ios = svg(64, 64, f'<path fill="#000" d="{d}"/>')
        write(BRAND / f"ios/loupe-{mood}.svg", ios)
        subprocess.run(["rsvg-convert", "-f", "pdf", "-o", str(BRAND / f"ios/loupe-{mood}.pdf")], input=ios.encode(), check=True,
                       env={**os.environ, "SOURCE_DATE_EPOCH": "0"})

    moods = " | ".join(json.dumps(m) for m in MOODS)
    parts = " | ".join(json.dumps(n) for n in sorted({n for p in MOODS.values() for n in p}))
    write(REACT / "shapes.ts", f"""// Written by brand/build.py. Do not edit.
export type Mood = {moods};
export type Part = {parts};
export interface Shape {{
  d: string;
  /** Stroke width. Without it the shape is filled. */
  w?: number;
  cap?: "butt" | "round";
}}

export const loupe: Record<Mood, Partial<Record<Part, Shape[]>>> = {json.dumps(MOODS, indent=2)};

export const mark =
  {json.dumps(mark)};

/** The letters, on a {num(word_w)} x 64 box. */
export const word =
  {json.dumps(word)};
""")

    scenes(bold, regular, loupe, logo)
    icons(loupe["idle"], mark)


# (level, message). The one error is what Loupe looks at.
LOG = [
    ("info", "GET /api/orders 200 18ms"),
    ("info", "GET /api/orders 200 21ms"),
    ("error", "POST /api/pay 502 3004ms"),
    ("info", "GET /api/orders 200 17ms"),
    ("info", "GET /healthz 200 1ms"),
]


def log_lines(regular, bold, x, y, size, gap, fg, dim):
    out = ""
    for i, (level, text) in enumerate(LOG):
        hot = level == "error"
        out += f'<path fill="{fg if hot else dim}" d="{(bold if hot else regular).path(f"{level:<7}{text}", x, y + i * gap, size)}"/>'
    return out


def scenes(bold, regular, loupe, logo):
    for theme, fg, bg, dim, mid in (("light", INK, PAPER, "#b4b4b4", "#5c5c5c"), ("dark", PAPER, INK, "#6a6a6a", "#a3a3a3")):
        k = 1.35
        art = f'<path fill="{bg}" d="M0 0h1280v320H0z"/>'
        art += f'<g fill="{fg}" transform="translate(68 88) scale({k})">{logo}</g>'
        art += f'<path fill="{mid}" d="{regular.path("Logs for you and your agents.", 72, 232, 20)}"/>'
        art += log_lines(regular, bold, 568, 104, 18, 32, fg, dim)
        art += f'<path fill="{fg}" transform="translate(1032 67) scale(2.75)" d="{loupe["searching"]}"/>'
        write(BRAND / f"banner-{theme}.svg", svg(1280, 320, art, title="Lens. Logs for you and your agents."))
    art = f'<path fill="{PAPER}" d="M0 0h1200v630H0z"/>'
    art += f'<g fill="{INK}" transform="translate(76 70) scale(1.6)">{logo}</g>'
    art += f'<path fill="{INK}" d="{bold.path("Logs for you", 80, 300, 52, .57)}{bold.path("and your agents.", 80, 366, 52, .57)}"/>'
    art += log_lines(regular, bold, 80, 436, 20, 34, INK, "#a8a8a8")
    art += f'<path fill="{INK}" transform="translate(688 167) scale(6.75)" d="{loupe["searching"]}"/>'
    PUBLIC.mkdir(parents=True, exist_ok=True)
    png(svg(1200, 630, art), 1200, True).save(PUBLIC / "og.png", optimize=True)


# Between the middle of the bounding box and the middle of the body, so icons look centred.
CENTRE = (31, 32.5)


def tile(d, fg, bg, share, size=1024):
    """Loupe on a square, sized so that its longest side is `share` of the tile."""
    k = size * share / 60
    x, y = size / 2 - CENTRE[0] * k, size / 2 - CENTRE[1] * k
    back = f'<path id="background" fill="{bg}" d="M0 0h{size}v{size}H0z"/>' if bg else ""
    return svg(size, size, f'{back}<path id="loupe" fill="{fg}" transform="translate({num(x)} {num(y)}) scale({k:.4f})" d="{d}"/>')


def icons(idle, mark):
    write(PUBLIC / "favicon.svg", svg(
        64, 64, f'<style>path{{fill:{INK}}}@media(prefers-color-scheme:dark){{path{{fill:{PAPER}}}}}</style><path fill="{INK}" d="{mark}"/>'))
    # favicon.ico cannot adapt, so the mark gets a paper edge and glass that stay visible on dark tabs.
    sticker = svg(64, 64, f'<g fill="{PAPER}" stroke="{PAPER}"><path stroke-width="8" d="{mark}"/><path d="{disc(24, 32, 17)}"/></g><path fill="{INK}" d="{mark}"/>')
    small = [png(sticker, s) for s in (16, 32, 48)]
    small[-1].save(PUBLIC / "favicon.ico", sizes=[(s.width, s.height) for s in small], append_images=small[:-1])

    app = tile(idle, INK, PAPER, .66)
    for name, size in (("apple-touch-icon", 180), ("icon-192", 192), ("icon-512", 512)):
        png(app, size, True).save(PUBLIC / f"{name}.png", optimize=True)
    # Android may crop to the inner 80 % circle.
    png(tile(idle, INK, PAPER, .54), 512, True).save(PUBLIC / "icon-maskable-512.png", optimize=True)
    write(PUBLIC / "site.webmanifest", json.dumps({
        "name": "Lens", "short_name": "Lens", "description": "Logs for you and your agents.",
        "start_url": "/", "scope": "/", "display": "standalone", "background_color": PAPER, "theme_color": PAPER,
        "icons": [
            {"src": "/favicon.svg", "type": "image/svg+xml", "sizes": "any"},
            {"src": "/icon-192.png", "type": "image/png", "sizes": "192x192"},
            {"src": "/icon-512.png", "type": "image/png", "sizes": "512x512"},
            {"src": "/icon-maskable-512.png", "type": "image/png", "sizes": "512x512", "purpose": "maskable"},
        ]}, indent=2) + "\n")

    write(BRAND / "ios/icon.svg", tile_layers(INK, PAPER))
    for theme, fg, bg in (("light", INK, PAPER), ("dark", PAPER, INK), ("tinted", "#ffffff", "#000000")):
        png(tile(idle, fg, bg, .66), 1024, True).save(BRAND / f"ios/icon-{theme}.png", optimize=True)


def tile_layers(fg, bg):
    """The icon master with one group per layer, back to front, for Icon Composer."""
    k = 1024 * .66 / 60
    place = f'transform="translate({num(512 - CENTRE[0] * k)} {num(512 - CENTRE[1] * k)}) scale({k:.4f})"'
    idle = MOODS["idle"]
    layers = {"tail": outline({"tail": idle["tail"]}), "body": outline({"feet": idle["feet"], "body": idle["body"]}), "pupil": outline({"pupil": idle["pupil"]})}
    inner = f'<path id="background" fill="{bg}" d="M0 0h1024v1024H0z"/>'
    inner += "".join(f'<g id="{n}"><path fill="{fg}" {place} d="{d}"/></g>' for n, d in layers.items())
    return svg(1024, 1024, inner)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    main(*sys.argv[1:])
