# Brand

Lens is black and white. The mascot is **Loupe**, a small round animal whose body is a lens: one big eye behind
glass, a handle for a tail, two stub feet.

| File | Use |
|---|---|
| `logo.svg` | mark and wordmark together, the default |
| `mark.svg` | small sizes, 16 to 48 px. Drawn on a 16 px grid, sharpest at multiples of 16 |
| `loupe-*.svg` | the mascot, from 24 px up: `idle`, `searching`, `alert`, `happy`, `asleep` |
| `banner-light.svg`, `banner-dark.svg` | 1280 x 320 README banner |
| `ios/icon.svg` | 1024 px app icon with one group per layer: `background`, `tail`, `body`, `pupil` |
| `ios/icon-light.png`, `-dark.png`, `-tinted.png` | the same icon, flat, for an asset catalog |
| `ios/loupe-*.svg`, `ios/loupe-*.pdf` | the moods as one filled path each, for template images |

The web app has its own animated copies in `web/src/brand`. Favicons, PWA icons and the social image are in `web/public`.

## Rules

- Ink `#0a0a0a` on paper `#fafafa`, or paper on ink. Nothing else, no gradients, shadows or outlines.
- The glass and the closed eye are holes. Let the background show through, do not fill them.
- Keep a quarter of the height free around the logo and the mark.
- Do not mirror, rotate or stretch. Loupe looks left, towards the text it stands next to, so place it on the right of text.
- On the landing page Loupe turns into the glass under the pointer and back: eye and feet go, body and handle stay. The
  only colour there is red, for the full stop of the headline and the failures inside it. The drawing is in
  `web/src/pages/landing/shader.ts` and uses the geometry of `build.py`, so change both.
- The wordmark is lowercase `lens`. In sentences write Lens.
- One Loupe per screen. Pick the mood by what happened:

| Mood | When |
|---|---|
| `idle` | nothing to report, landing page, sign in |
| `searching` | a query runs, no results for this filter |
| `alert` | a monitor fires, a request failed |
| `happy` | setup finished, first event arrived |
| `asleep` | no data yet, 404 |

The SVGs use `currentColor`. Inlined, they take the text colour. In an `<img>` they are black, so use the banners
where the background can be dark:

```html
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/banner-dark.svg">
  <img src="brand/banner-light.svg" alt="Lens. Logs for you and your agents." width="640">
</picture>
```

## React

```tsx
import { Loupe, Mark, Wordmark } from "./brand";

<Wordmark height={24} />
<Mark size={16} />
<Loupe mood="asleep" size={120} title="No logs yet" />
```

Without a `title`, Loupe and Mark are hidden from screen readers. Animation stops when the system asks for reduced motion.

## Changing the shapes

All files, including `web/src/brand/shapes.ts`, are written by `build.py`. Edit the geometry there and run:

```sh
pip install fonttools skia-pathops pillow
python brand/build.py CommitMono-700-Regular.otf CommitMono-400-Regular.otf
```

It needs `rsvg-convert` (librsvg). Loupe sits on a 64 unit grid with two stroke weights, 5 and 8. The body is a circle
of radius 22 at (27, 35), the glass a circle of radius 14 at (24, 32), the pupil a circle of radius 8.

The lettering is [Commit Mono](https://github.com/eigilnikolajsen/commit-mono) by Eigil Nikolajsen, SIL Open Font
License 1.1, converted to outlines.
