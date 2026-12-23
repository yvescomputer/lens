// Moves the opening of the landing page: scrolling flies into the full stop of the headline and through a
// tunnel of failures, what the visitor types becomes the headline, and Loupe is the glass under the pointer.
// The page works without any of this, see Landing.tsx.
import { Field, type Scene } from './field'

export const clamp = (x: number, a = 0, b = 1) => Math.min(b, Math.max(a, x))
export const mix = (a: number, b: number, t: number) => a + (b - a) * t
/** 0 before a, 1 after b, smooth in between. */
export const ramp = (x: number, a: number, b: number) => {
  const t = clamp((x - a) / (b - a))
  return t * t * (3 - 2 * t)
}

/** Where things happen, in screen heights scrolled. The section is as long as END plus one screen. */
export const DIVE = [0.06, 1.35] as const
export const EXIT = [1.45, 2.65] as const
export const COUNT = [2.55, 3.3] as const
export const ASK = [3.4, 4.8] as const
export const CALM = [4.75, 5.3] as const
export const END = 5.75

type Point = { x: number; y: number }
const SMALL = 'button, a, p, input, .copy, .site-head'

/** Something that follows its target like a weight on a spring. */
export class Spring {
  v = 0
  constructor(public x: number, private stiff: number) {}
  to(target: number, dt: number) {
    // Critically damped, solved exactly, so a slow frame cannot make it swing.
    const w = this.stiff
    const d = this.x - target
    const k = (this.v + w * d) * dt
    const e = Math.exp(-w * dt)
    this.x = target + (d + k) * e
    this.v = (this.v - w * k) * e
    return this.x
  }
}

/** Follows the pointer over an element. Gives nothing while Loupe should mind their own business. */
export function watch(root: HTMLElement, screen: HTMLElement) {
  let at: Point | undefined
  let seen = -1e9
  let touch = false
  const move = (e: PointerEvent) => {
    const box = screen.getBoundingClientRect()
    touch = e.pointerType === 'touch'
    seen = performance.now()
    at = e.target instanceof Element && e.target.closest(SMALL) ? undefined : { x: e.clientX - box.left, y: e.clientY - box.top }
  }
  const leave = (e: PointerEvent) => {
    if (e.pointerType !== 'touch') at = undefined
  }
  root.addEventListener('pointermove', move, { passive: true })
  root.addEventListener('pointerdown', move, { passive: true })
  root.addEventListener('pointerleave', leave)
  return {
    /** A finger leaves nothing behind, so its place is forgotten after a while. */
    get at() { return at && (!touch || performance.now() - seen < 2600) ? at : undefined },
    get quiet() { return performance.now() - seen },
    stop() {
      root.removeEventListener('pointermove', move)
      root.removeEventListener('pointerdown', move)
      root.removeEventListener('pointerleave', leave)
    },
  }
}

/** Runs `frame` while the element is on the screen, and `measure` when its size changes. */
export function run(screen: HTMLElement, field: Field, measure: () => void, frame: (time: number, dt: number) => void) {
  let id = 0
  let last = 0
  let near = true
  const start = performance.now()
  const tick = (now: number) => {
    id = requestAnimationFrame(tick)
    // The springs are solved exactly, so slow frames may take the time they really took.
    const dt = Math.min(0.5, (now - last) / 1000)
    last = now
    if (near) frame((now - start) / 1000, dt)
  }
  const sizes = new ResizeObserver(measure)
  const sight = new IntersectionObserver(([e]) => { near = e!.isIntersecting })
  const theme = new MutationObserver(() => field.colours())
  const dark = matchMedia('(prefers-color-scheme: dark)')
  const colours = () => field.colours()
  sizes.observe(screen)
  sight.observe(screen)
  theme.observe(document.documentElement, { attributeFilter: ['data-theme'] })
  dark.addEventListener('change', colours)
  id = requestAnimationFrame(tick)
  return () => {
    cancelAnimationFrame(id)
    sizes.disconnect()
    sight.disconnect()
    theme.disconnect()
    dark.removeEventListener('change', colours)
    field.close()
  }
}

/** The middle and half the width of the full stop, found by drawing it. */
function dot(font: string): { x: number; y: number; r: number } {
  const c = document.createElement('canvas').getContext('2d', { willReadFrequently: true })!
  c.canvas.width = c.canvas.height = 200
  c.font = font.replace(/[\d.]+px/, '200px')
  c.fillText('.', 0, 160)
  const { data } = c.getImageData(0, 0, 200, 200)
  let [a, b, t, l] = [200, 0, 200, 0]
  for (let y = 0; y < 200; y++) {
    for (let x = 0; x < 200; x++) {
      if (data[(y * 200 + x) * 4 + 3]! < 128) continue
      a = Math.min(a, x)
      b = Math.max(b, x + 1)
      t = Math.min(t, y)
      l = Math.max(l, y + 1)
    }
  }
  return { x: (a + b) / 400, y: ((t + l) / 2 - 160) / 200, r: Math.max(b - a, l - t) / 400 }
}

const TIGHT = 0.545 // from one letter to the next in the headline, in em

/** Breaks a text into the lines that let it be as large as possible. It breaks inside of a word only when that helps a lot. */
export function setLarge(text: string, width: number, height: number, broken = 0.55): { size: number; lines: string[] } {
  let best = { size: 0, lines: [text] }
  let most = 0
  const parts = text.match(/[^\s._/-]+[._/-]*\s*|[._/-]+\s*/g) ?? [text]
  const longest = Math.max(...parts.map((p) => p.trim().length))
  for (let per = 1; per <= text.length; per++) {
    const lines: string[] = []
    for (const part of parts) {
      const last = lines.at(-1)
      if (last !== undefined && (last + part).trimEnd().length <= per) lines[lines.length - 1] = last + part
      else for (let i = 0; i < part.trimEnd().length; i += per) lines.push(i + per < part.trimEnd().length ? part.slice(i, i + per) : part.slice(i))
    }
    if (lines.length > 3) continue
    const set = lines.map((l) => l.trimEnd())
    // One more letter for the full stop.
    const widest = Math.max(...set.map((l, i) => l.length + (i === set.length - 1 ? 1 : 0)))
    const size = Math.min(width / (widest * TIGHT), height / (set.length * 0.93))
    const worth = size * (per < longest ? broken : 1)
    if (worth <= most) continue
    most = worth
    best = { size, lines: set }
  }
  return best
}

/** Draws what the visitor typed where the headline was. Returns the full stop. */
export function engraveTyped(c: CanvasRenderingContext2D, text: string, box: { x: number; y: number; width: number; height: number }, broken?: number): [number, number, number] {
  const { size, lines } = setLarge(text, box.width, box.height, broken)
  const font = `700 ${size}px "Commit Mono", monospace`
  c.font = font
  c.fillStyle = '#f00'
  const top = box.y + (box.height - lines.length * size * 0.93) / 2
  let end: [number, number] = [box.x, top]
  lines.forEach((line, y) => {
    const base = top + y * size * 0.93 + size * 0.77
    ;[...line].forEach((letter, x) => c.fillText(letter, box.x + x * size * TIGHT, base))
    end = [box.x + line.length * size * TIGHT, base]
  })
  const d = dot(font)
  return [end[0] + d.x * size, end[1] + d.y * size, d.r * size]
}

/** Draws the letters of an element where the browser has put them. Returns the full stop, which is left out. */
function engrave(c: CanvasRenderingContext2D, title: HTMLElement, origin: DOMRect): [number, number, number] {
  const style = getComputedStyle(title)
  const font = `${style.fontWeight} ${style.fontSize} "Commit Mono", monospace`
  c.font = font
  c.fillStyle = '#f00'
  const rise = c.measureText('x').fontBoundingBoxAscent
  let stop: [number, number, number] = [0, 0, 0]
  const walk = document.createTreeWalker(title, NodeFilter.SHOW_TEXT)
  const range = document.createRange()
  for (let node = walk.nextNode(); node; node = walk.nextNode()) {
    for (let i = 0; i < node.textContent!.length; i++) {
      const letter = node.textContent![i]!
      if (!letter.trim()) continue
      range.setStart(node, i)
      range.setEnd(node, i + 1)
      const box = range.getBoundingClientRect()
      const [x, y] = [box.left - origin.left, box.top - origin.top + rise]
      if (letter === '.') {
        const d = dot(font)
        const em = parseFloat(style.fontSize)
        stop = [x + d.x * em, y + d.y * em, d.r * em]
      } else c.fillText(letter, x, y)
    }
  }
  return stop
}

const clear = (c: CanvasRenderingContext2D, el: Element | null, origin: DOMRect, room: number) => {
  if (!el) return
  const box = el.getBoundingClientRect()
  c.fillStyle = '#0f0'
  c.fillRect(box.left - origin.left - room, box.top - origin.top - room * 0.6, box.width + room * 2, box.height + room * 1.2)
}

export const smallCell = (width: number) => (width < 700 ? 3.1 : clamp(width / 420, 3.4, 5))
export const BLINK = (time: number) => {
  const t = time % 4.6
  return t > 4.4 ? Math.abs(t - 4.5) / 0.1 : 1
}

export function still(field: Field, cell: number): Scene {
  return {
    time: 0, print: 1, cell, cellBig: cell, stop: [0, 0, 0], anchor: [0, 0], zoom: 1, zoomEnd: 1, focus: 0, travel: 0, bend: [0, 0], exit: 0, shocks: [], hole: [0, 0, 0, 0], wall: 0, wipe: 0,
    cipher: false, loupe: [field.width / 2, field.height / 2, 5, 0], gaze: [0, 0], sway: 0, blink: 1, show: 1,
  }
}

/** Clicks throw waves through the letters. */
export function waves(screen: HTMLElement) {
  let all: { x: number; y: number; at: number }[] = []
  const add = (x: number, y: number) => { all = [...all.slice(-2), { x, y, at: performance.now() }] }
  const down = (e: PointerEvent) => {
    if (e.target instanceof Element && e.target.closest(SMALL)) return
    const box = screen.getBoundingClientRect()
    add(e.clientX - box.left, e.clientY - box.top)
  }
  screen.addEventListener('pointerdown', down)
  return {
    add,
    get now() { return all.map((w) => [w.x, w.y, (performance.now() - w.at) / 1000] as const) },
    stop: () => screen.removeEventListener('pointerdown', down),
  }
}

export interface Stage {
  /** Makes this the headline and lights up its lines on the wall. '' brings the headline of the page back. */
  type(text: string): void
  close(): void
}

/** What lights up on the wall with each step of the agent. '' is everything. */
export type Sights = readonly string[]

/** The opening, or nothing if this browser cannot draw it. */
export function openStage(root: HTMLElement, text: Uint8Array<ArrayBuffer>, sights: Sights, onLost: () => void): Stage | undefined {
  const $ = <T extends HTMLElement>(s: string) => root.querySelector<T>(s)!
  const canvas = $<HTMLCanvasElement>('canvas')
  const screen = $('.screen')
  const [title, copy, count, ask, found] = [$('h1'), $('.copy'), $('.count'), $('.ask'), $('.found')]
  const steps = [...ask.querySelectorAll<HTMLElement>('li')]
  const perches = [$('.opening .perch'), $('.found .perch')] as const
  const field = Field.open(canvas, text)
  if (!field) return
  canvas.addEventListener('webglcontextlost', onLost)

  let ready = false
  let typed = ''
  let stop: [number, number, number] = [0, 0, 0]
  let homes: { x: number; y: number; u: number }[] = []
  let holes: [number, number, number, number][] = []
  let marks: Point[] = []
  let high = innerHeight
  let small = 4
  const pointer = watch(screen, screen)
  const wave = waves(screen)
  const dots = [new Spring(0, 22), new Spring(0, 22), new Spring(0, 22)] as const

  const letters = (box: DOMRect) => (c: CanvasRenderingContext2D) => {
    // A soft edge has a smooth middle, which is what the shader cuts along.
    c.filter = 'blur(2px)'
    if (typed) {
      const t = title.getBoundingClientRect()
      const free = homes[0] ? homes[0].x - 24 * homes[0].u - 20 : box.width
      const left = t.left - box.left
      stop = engraveTyped(c, typed, { x: left, y: t.top - box.top, width: (box.width < 760 ? box.width - left : free) - left, height: t.height })
    } else stop = engrave(c, title, box)
  }
  const free = (box: DOMRect) => (c: CanvasRenderingContext2D) => {
    clear(c, copy, box, 0)
    const head = document.querySelector('.site-head')
    for (const el of head?.children ?? []) if (!el.matches('.skip')) clear(c, el, new DOMRect(0, -scrollY), 14)
  }

  const measure = () => {
    const box = screen.getBoundingClientRect()
    if (!box.width) return
    const { width, height } = box
    high = height
    small = smallCell(width)
    // The parts move while the page scrolls. They are measured where they rest.
    for (const el of [copy, count, ask, found]) el.style.transform = 'none'
    homes = perches.map((el) => {
      const b = el.getBoundingClientRect()
      const u = Math.min(b.width, b.height) / 64
      return { x: b.left - box.left + 24 * u, y: b.bottom - box.top - (60 - 32) * u, u }
    })
    field.resize(width, height, letters(box), free(box))
    dots.forEach((d, i) => { [d.x, d.v] = [stop[i]!, 0] })
    const hole = (el: HTMLElement): [number, number, number, number] => {
      const b = el.getBoundingClientRect()
      return [b.left - box.left - 26, b.top - box.top - 20, b.right - box.left + 26, b.bottom - box.top + 20]
    }
    holes = [hole(count), hole(ask), hole(found.firstElementChild as HTMLElement)]
    marks = steps.map((el) => {
      const b = el.getBoundingClientRect()
      return { x: b.right - box.left, y: b.top - box.top + b.height / 2 }
    })
    ready = true
  }

  const start = homes[0] ?? { x: 0, y: 0, u: 4 }
  const [x, y, u, animal] = [new Spring(start.x, 13), new Spring(start.y, 13), new Spring(start.u, 11), new Spring(1, 11)]
  const [gx, gy, sway] = [new Spring(0, 16), new Spring(0, 16), new Spring(0, 9)]
  const [bx, by, focus] = [new Spring(0, 5), new Spring(0, 5), new Spring(0, 10)]
  let last = -1
  let v = -1
  let placed = false
  const shown = new Map<HTMLElement, number>()
  const show = (el: HTMLElement, opacity: number, lift = 0) => {
    const key = Math.round(opacity * 200) + lift
    if (shown.get(el) === key) return
    shown.set(el, key)
    el.style.opacity = String(opacity)
    el.style.transform = lift ? `translateY(${lift.toFixed(1)}px)` : 'none'
    el.style.visibility = opacity < 0.01 ? 'hidden' : 'visible'
  }

  const frame = (time: number, dt: number) => {
    if (!ready) return
    const { width, height } = field
    const scrolled = clamp(-root.getBoundingClientRect().top / high, 0, END)
    v = v < 0 ? scrolled : v + (scrolled - v) * (1 - Math.exp(-dt * 11))
    if (Math.abs(scrolled - v) < 5e-4) v = scrolled

    dots.forEach((d, i) => d.to(stop[i]!, dt))
    const dive = ramp(v, ...DIVE)
    const spot = dots.map((d) => d.x) as [number, number, number]
    const anchor = [mix(spot[0], width / 2, dive), mix(spot[1], height / 2, dive)] as const
    const zoomEnd = (Math.hypot(width, height) / 2 / Math.max(spot[2], 1)) * 1.12
    const zoom = Math.exp(Math.log(zoomEnd) * dive)
    // The far end of the tunnel comes closer at an even pace, so it grows faster and faster.
    const near = clamp((v - EXIT[0]) / (EXIT[1] - EXIT[0]))
    const exit = near > 0 ? Math.exp(mix(Math.log(FAR), Math.log(1.08), 1 - (1 - near) ** 1.6)) : 0
    const travel = near > 0 ? -1 / exit / WIDE : -1 / FAR / WIDE - (EXIT[0] - v) * 1400
    const calm = ramp(v, ...CALM)
    const awake = v > CALM[0]

    show(copy, 1 - ramp(v, 0.04, 0.3), -60 * ramp(v, 0.04, 0.3))
    show(count, ramp(v, COUNT[0], COUNT[0] + 0.16) * (1 - ramp(v, COUNT[1] - 0.05, COUNT[1] + 0.08)))
    show(ask, ramp(v, ASK[0], ASK[0] + 0.12) * (1 - ramp(v, ASK[1] - 0.08, ASK[1])))
    show(found, ramp(v, CALM[0] + 0.28, CALM[1]), 40 * (1 - ramp(v, CALM[0] + 0.28, CALM[1])))
    const each = (ASK[1] - 0.25 - ASK[0] - 0.1) / steps.length
    let step = -1
    steps.forEach((el, i) => {
      const t = ramp(v, ASK[0] + 0.1 + i * each, ASK[0] + 0.1 + (i + 0.5) * each)
      if (t > 0.5) step = i
      show(el, t, 14 * (1 - t))
    })
    const seen = v > ASK[0] ? (sights[step] ?? '') : v < DIVE[1] ? typed : ''
    field.find(seen)
    focus.to(seen ? 1 : 0, dt)
    if (step !== last && step > last && !awake) wave.add(x.x, y.x)
    last = step

    // Loupe sits next to the headline until the pointer needs a glass, and next to the answer at the end.
    const scripted = v > COUNT[0] - 0.2
    let to: { x: number; y: number; u: number } = homes[awake ? 1 : 0]!
    let tool = false
    const glass = clamp(Math.min(width, height) * 0.165, 62, 170) / 19.4
    if (!awake) {
      const at = pointer.at
      if (at && !(scripted && inside(at, holes[v < ASK[0] ? 0 : 1]!, glass * 14))) {
        to = { ...at, u: glass }
        tool = true
      } else if (scripted) {
        const mark = marks[Math.max(step, 0)]!
        to = v < ASK[0] - 0.05
          ? { x: width * 0.76 + Math.sin(time * 0.7) * width * 0.07, y: height * 0.74 + Math.cos(time * 0.9) * height * 0.06, u: glass }
          : width - holes[1]![2] < glass * 40
            ? { x: width * 0.72, y: holes[1]![3] + glass * 17, u: glass * 0.8 }
            : { x: Math.min(width - glass * 24, mark.x + glass * 26), y: mark.y, u: glass * 0.8 }
        tool = true
      } else if (v > 0.12 || (pointer.quiet > 5000 && !typed && time > 2.4 && time % 15 < 9)) {
        // Nobody holds the glass, so it reads the headline on its own.
        const t = (time % 15) * 0.7
        to = v > 0.12
          ? { x: anchor[0] + Math.min(spot[2] * zoom * 0.5, width * 0.26), y: anchor[1] + Math.min(spot[2] * zoom * 0.45, height * 0.24), u: glass }
          : { x: mix(0.16, 0.6, 0.5 - 0.5 * Math.cos(t)) * width, y: stop[1] - height * (0.24 + 0.16 * Math.cos(t * 1.9)), u: glass }
        tool = true
      }
    }
    if (!placed) {
      placed = true
      ;[x.x, y.x, u.x, animal.x] = [to.x, to.y, to.u, tool ? 0 : 1]
    }
    const before = x.x
    x.to(to.x, dt)
    y.to(to.y, dt)
    u.to(to.u, dt)
    animal.to(tool ? 0 : 1, dt)
    sway.to(clamp((x.x - before) / Math.max(dt, 0.004) / 2600, -0.5, 0.5) + 0.05 * Math.sin(time * 1.2), dt)
    const look = pointer.at ?? { x: awake ? 0 : stop[0], y: awake ? height * 0.4 : stop[1] }
    const far = Math.max(Math.hypot(look.x - x.x, look.y - y.x), 40)
    gx.to(((look.x - x.x) / far) * 4.6 + 3, dt)
    gy.to(((look.y - y.x) / far) * 4.6 + 1, dt)
    screen.dataset.glass = String(tool && !!pointer.at)

    const lead = pointer.at ?? { x: width * (0.5 + 0.3 * Math.sin(time * 0.6)), y: height * (0.5 + 0.3 * Math.cos(time * 0.47)) }
    bx.to((lead.x / width - 0.5) * 0.42, dt)
    by.to((lead.y / height - 0.5) * 0.3, dt)

    const from = homes[1]!
    const reach = Math.hypot(Math.max(from.x, width - from.x), Math.max(from.y, height - from.y)) + 20
    const part = v < (COUNT[1] + ASK[0]) / 2 ? 0 : v < CALM[0] + 0.05 ? 1 : 2
    const open = part === 2 || Number([count, ask][part]!.style.opacity) > 0.02
    field.draw({
      ...still(field, small),
      time,
      print: time / 1.25,
      focus: clamp(focus.x),
      travel,
      bend: [bx.x * dive, by.x * dive],
      exit,
      shocks: wave.now,
      cellBig: clamp(width / 105, 8, 15),
      stop: spot,
      anchor,
      zoom,
      zoomEnd,
      hole: open ? holes[part]! : [0, 0, 0, 0],
      wall: mix(1, 0.34, ramp(v, COUNT[0], COUNT[0] + 0.2)),
      wipe: calm * reach,
      loupe: [x.x, y.x, u.x, clamp(animal.x)],
      gaze: [gx.x, gy.x],
      sway: sway.x,
      blink: BLINK(time),
    })
    // Without this the page brings back its own headline, for example when the browser holds back frames.
    root.dataset.drawn = ''
  }

  let end: (() => void) | undefined
  let gone = false
  void document.fonts.load('700 100px "Commit Mono"').then(() => {
    if (gone) return
    end = run(screen, field, measure, frame)
  })
  const close = () => {
    gone = true
    end?.()
    delete root.dataset.drawn
    pointer.stop()
    wave.stop()
    canvas.removeEventListener('webglcontextlost', onLost)
    for (const el of [copy, count, ask, found, ...steps]) el.removeAttribute('style')
  }
  const type = (next: string) => {
    if (next === typed) return
    typed = next
    const box = screen.getBoundingClientRect()
    if (ready) field.engrave(letters(box), free(box))
  }
  return { type, close }
}

const FAR = 0.012
/** The width of a letter on the wall of the tunnel, see failures() in shader.ts. */
const WIDE = ((Math.PI * 2) / 128) * (0.6 / 1.4)

export const inside = (p: Point, [a, b, c, d]: readonly [number, number, number, number], room: number) =>
  p.x > a - room && p.x < c + room && p.y > b - room && p.y < d + room

/** A field of unreadable letters. Under the glass they are logs. */
export function openCipher(root: HTMLElement, text: Uint8Array<ArrayBuffer>): (() => void) | undefined {
  const canvas = root.querySelector('canvas')!
  const field = Field.open(canvas, text)
  if (!field) return
  const pointer = watch(root, root)
  const wave = waves(root)
  let ready = false
  const measure = () => {
    const box = root.getBoundingClientRect()
    if (!box.width) return
    field.resize(box.width, box.height, () => {}, (c) => root.querySelectorAll('[data-clear]').forEach((el) => clear(c, el, box, 20)))
    ready = true
  }
  const [x, y, sway] = [new Spring(-200, 12), new Spring(200, 12), new Spring(0, 9)]
  const frame = (time: number, dt: number) => {
    if (!ready) return
    const { width, height } = field
    const glass = clamp(Math.min(width, height) * 0.24, 70, 170)
    const to = pointer.at ?? { x: width * (0.62 + 0.24 * Math.sin(time * 0.42)), y: height * (0.5 + 0.2 * Math.sin(time * 0.77)) }
    const before = x.x
    x.to(to.x, dt)
    y.to(to.y, dt)
    sway.to(clamp((x.x - before) / Math.max(dt, 0.004) / 2600, -0.5, 0.5), dt)
    field.draw({ ...still(field, clamp(width / 260, 4.4, 6)), time, cipher: true, shocks: wave.now, loupe: [x.x, y.x, glass / 19.4, 0], sway: sway.x })
  }
  let end: (() => void) | undefined
  let gone = false
  void document.fonts.load('700 100px "Commit Mono"').then(() => {
    if (!gone) end = run(root, field, measure, frame)
  })
  return () => {
    gone = true
    end?.()
    pointer.stop()
    wave.stop()
  }
}
