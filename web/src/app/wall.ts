// The wall above the setup: a headline cut out of the lines behind it. The lines are first the page that the
// agent reads, and then the logs that arrive. The page works without it, see Setup.tsx.
import type { LogEvent } from '../api'
import { Field, lineOf, pack } from '../pages/landing/field'
import { BLINK, clamp, engraveTyped, run, smallCell, Spring, still, watch, waves } from '../pages/landing/stage'

export interface Wall {
  /** Turns the headline into this one. */
  say(text: string): void
  write(lines: Uint8Array<ArrayBuffer>): void
  /** Lights up the lines with this text. '' lights nothing. */
  light(text: string): void
  /** Loupe takes the glass and reads along while somebody works. */
  busy(on: boolean): void
  /** Something arrived. */
  wave(): void
  close(): void
}

/** Text as lines of one length, so that the wall has no holes. */
export function wrap(text: string, width = 120): Uint8Array<ArrayBuffer> {
  const words = text.replace(/[`*|#]+/g, ' ').replace(/-{3,}/g, ' ').split(/\s+/).filter(Boolean)
  const lines: string[] = ['']
  for (const w of words) {
    if (lines.at(-1)!.length + w.length + 1 > width) lines.push('')
    lines[lines.length - 1] += `${w} `
  }
  return pack(lines, [])
}

export const wallOf = (events: LogEvent[]) => {
  const bad = (e: LogEvent) => e.level === 'error' || e.level === 'fatal'
  return pack(events.map(lineOf), events.filter(bad).map(lineOf))
}

export function openWall(root: HTMLElement, first: string, text: Uint8Array<ArrayBuffer>, onLost: () => void): Wall | undefined {
  const canvas = root.querySelector('canvas')!
  const [title, perch] = [root.querySelector<HTMLElement>('h1')!, root.querySelector<HTMLElement>('.perch')!]
  const field = Field.open(canvas, text)
  if (!field) return
  canvas.addEventListener('webglcontextlost', onLost)
  const pointer = watch(root, root)
  const wave = waves(root)
  let words = first
  let lit = ''
  let working = false
  let ready = false
  let stop: [number, number, number] = [0, 0, 0]
  let home = { x: 0, y: 0, u: 3 }

  const letters = (c: CanvasRenderingContext2D) => {
    c.filter = 'blur(2px)'
    const box = root.getBoundingClientRect()
    const t = title.getBoundingClientRect()
    stop = engraveTyped(c, words.replace(/\.$/, ''), { x: t.left - box.left, y: t.top - box.top, width: t.width, height: t.height }, 0.25)
  }
  const dots = [new Spring(0, 22), new Spring(0, 22), new Spring(0, 22)] as const
  const measure = () => {
    const box = root.getBoundingClientRect()
    if (!box.width) return
    const b = perch.getBoundingClientRect()
    const u = b.width / 64
    home = { x: b.left - box.left + 24 * u, y: b.bottom - box.top - 28 * u, u }
    field.resize(box.width, box.height, letters, () => {})
    dots.forEach((d, i) => { [d.x, d.v] = [stop[i]!, 0] })
    ready = true
  }

  const [x, y, u, animal] = [new Spring(0, 13), new Spring(0, 13), new Spring(3, 11), new Spring(1, 11)]
  const [gx, gy, sway, focus] = [new Spring(0, 16), new Spring(0, 16), new Spring(0, 9), new Spring(0, 8)]
  let placed = false
  const frame = (time: number, dt: number) => {
    if (!ready) return
    const { width, height } = field
    dots.forEach((d, i) => d.to(stop[i]!, dt))
    focus.to(lit ? 1 : 0, dt)
    const glass = clamp(Math.min(width * 0.17, height * 0.24), 46, 120) / 19.4
    const at = pointer.at
    const tool = !!at || working
    const to = at ? { ...at, u: glass }
      : working ? { x: width * (0.76 + 0.2 * Math.sin(time * 0.5)), y: height * (0.52 + 0.28 * Math.sin(time * 0.83)), u: glass }
        : home
    if (!placed) [x.x, y.x, u.x, animal.x, placed] = [to.x, to.y, to.u, tool ? 0 : 1, true]
    const before = x.x
    x.to(to.x, dt)
    y.to(to.y, dt)
    u.to(to.u, dt)
    animal.to(tool ? 0 : 1, dt)
    sway.to(clamp((x.x - before) / Math.max(dt, 0.004) / 2600, -0.5, 0.5) + 0.05 * Math.sin(time * 1.2), dt)
    const far = Math.max(Math.hypot(stop[0] - x.x, stop[1] - y.x), 40)
    gx.to(((stop[0] - x.x) / far) * 4.6 + 3, dt)
    gy.to(((stop[1] - y.x) / far) * 4.6 + 1, dt)
    root.dataset.glass = String(!!at)
    field.draw({
      ...still(field, smallCell(width)), time, print: time / 1.1, cellBig: clamp(width / 130, 7, 13), wall: 0.62, focus: clamp(focus.x), shocks: wave.now,
      stop: dots.map((d) => d.x) as [number, number, number], anchor: [stop[0], stop[1]], zoomEnd: 1e4,
      loupe: [x.x, y.x, u.x, clamp(animal.x)], gaze: [gx.x, gy.x], sway: sway.x, blink: BLINK(time),
    })
    root.dataset.drawn = ''
  }

  let end: (() => void) | undefined
  let gone = false
  void document.fonts.load('700 100px "Commit Mono"').then(() => {
    if (!gone) end = run(root, field, measure, frame)
  })
  return {
    say(next) {
      if (next === words) return
      words = next
      if (!ready) return
      field.engrave(letters, () => {})
      wave.add(stop[0], stop[1])
    },
    write: (lines) => field.write(lines),
    light(what) {
      lit = what
      field.find(what)
    },
    busy(on) { working = on },
    wave: () => ready && wave.add(field.width * (0.15 + 0.7 * Math.random()), field.height * (0.2 + 0.6 * Math.random())),
    close() {
      gone = true
      end?.()
      delete root.dataset.drawn
      pointer.stop()
      wave.stop()
      canvas.removeEventListener('webglcontextlost', onLost)
    },
  }
}
