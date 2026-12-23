import type { LogEvent } from '../../api'
import { clockMs } from '../../lib/time'
import { FRAGMENT, VERTEX } from './shader'

const WIDTH = 128
const ROWS = 768
const FAILURES = 256
const LENGTH = 124

/** The width of a letter of Commit Mono, in em. */
export const ADVANCE = 0.6
/** The height of a line, in em. */
export const LEADING = 1.4

/** Everything the shader needs for one picture. Lengths are CSS pixels. */
export interface Scene {
  time: number
  print: number
  cell: number
  cellBig: number
  stop: readonly [number, number, number]
  anchor: readonly [number, number]
  zoom: number
  zoomEnd: number
  /** How much the lines that were not searched for step back. */
  focus: number
  travel: number
  bend: readonly [number, number]
  exit: number
  /** Up to three waves: middle and age in seconds. */
  shocks: readonly (readonly [number, number, number])[]
  hole: readonly [number, number, number, number]
  wall: number
  wipe: number
  cipher: boolean
  loupe: readonly [number, number, number, number]
  gaze: readonly [number, number]
  sway: number
  blink: number
  show: number
}

/** One event as one line, with as many fields as fit. */
export function lineOf(e: LogEvent): string {
  const fields: string[] = []
  const add = (of: Record<string, unknown>, before = '') => {
    for (const [k, v] of Object.entries(of)) {
      if (v && typeof v === 'object') add(v as Record<string, unknown>, `${before}${k}.`)
      else if (!String(v).includes('\n')) fields.push(`${before}${k}=${String(v)}`)
    }
  }
  // What people look for comes first, since long lines are cut.
  const { version, region, kind: _, name: __, parent_span_id: ___, ...rest } = e.attrs ?? {}
  add({ ...(version ? { version } : {}), ...(region ? { region } : {}), ...rest })
  if (e.trace_id) fields.push(`trace_id=${e.trace_id}`)
  fields.push(`id=${e._id}`)
  return `${clockMs(e._time)} ${(e.level ?? '').padEnd(5)} ${(e.service ?? '').padEnd(8)} ${e.message ?? ''}  ${fields.join(' ')}`.slice(0, LENGTH)
}

/** Puts the lines into rows of bytes. Short lists repeat. */
export function pack(ordinary: string[], failed: string[]): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(WIDTH * (ROWS + FAILURES)).fill(32)
  const put = (from: number, count: number, lines: string[]) => {
    if (!lines.length) return
    for (let y = 0; y < count; y++) {
      const line = lines[y % lines.length]!.slice(0, LENGTH)
      for (let x = 0; x < line.length; x++) {
        const code = line.charCodeAt(x)
        out[(from + y) * WIDTH + x] = code > 31 && code < 127 ? code : 63
      }
    }
  }
  put(0, ROWS, ordinary)
  put(ROWS, FAILURES, failed)
  return out
}

/** Marks where a text stands in packed lines: 255 for its letters, 90 for the rest of the line. Case does not matter. */
export function search(text: Uint8Array, find: string): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(text.length)
  const want = [...find.toLowerCase()].map((c) => c.charCodeAt(0))
  if (!want.length) return out
  const lower = (c: number) => (c > 64 && c < 91 ? c + 32 : c)
  for (let row = 0; row < text.length; row += WIDTH) {
    let found = false
    for (let x = 0; x + want.length <= LENGTH; x++) {
      let i = 0
      while (i < want.length && lower(text[row + x + i]!) === want[i]) i++
      if (i < want.length) continue
      if (!found) out.fill(90, row, row + LENGTH)
      found = true
      out.fill(255, row + x, row + x + i)
      x += i - 1
    }
  }
  return out
}

/** The printable ASCII letters in a grid of 16 x 6, white on black. */
function atlas(): HTMLCanvasElement {
  const [w, h] = [64, 64 / ADVANCE * LEADING]
  const canvas = document.createElement('canvas')
  canvas.width = 1024
  canvas.height = Math.round(h * 6)
  const c = canvas.getContext('2d')!
  c.fillStyle = '#000'
  c.fillRect(0, 0, canvas.width, canvas.height)
  c.fillStyle = '#fff'
  const em = w / ADVANCE
  c.font = `500 ${em}px "Commit Mono", monospace`
  c.textBaseline = 'alphabetic'
  for (let i = 1; i < 95; i++) c.fillText(String.fromCharCode(32 + i), (i % 16) * w, Math.floor(i / 16) * h + h * 0.72)
  return canvas
}

const NAMES = ['Atlas', 'Text', 'Mask', 'Lit', 'Swap', 'Focus', 'Travel', 'Bend', 'Exit', 'Shock', 'View', 'Scale', 'Time', 'Print', 'Ink', 'Paper', 'Alarm', 'Cell', 'CellBig', 'Stop', 'Anchor', 'Zoom', 'ZoomEnd', 'Hole', 'Wall', 'Wipe', 'Cipher', 'Loupe', 'Gaze', 'Sway', 'Blink', 'Show'] as const

/** Browsers do not count their own software renderer as a caveat, but it is far too slow for this. */
function drawnByTheProcessor(gl: WebGL2RenderingContext): boolean {
  let name = String(gl.getParameter(gl.RENDERER))
  // Chrome and Safari say who draws only when asked this way. Firefox warns about it and answers above.
  if (/webkit/i.test(name)) {
    const more = gl.getExtension('WEBGL_debug_renderer_info')
    if (more) name = String(gl.getParameter(more.UNMASKED_RENDERER_WEBGL))
  }
  return /swiftshader|llvmpipe|softpipe|software|basic render/i.test(name)
}

/** Draws scenes on a canvas. `open` gives nothing when the browser would have to draw them without a graphics card. */
export class Field {
  private at: Record<(typeof NAMES)[number], WebGLUniformLocation | null>
  private frames = 0
  private slow = 0
  private spent = 0
  private last = 0
  private painted?: { canvas: HTMLCanvasElement; letters: HTMLCanvasElement }
  private swapped = 0
  private lit = ''
  private sharp = Math.min(devicePixelRatio || 1, 2)
  width = 0
  height = 0

  static open(canvas: HTMLCanvasElement, text: Uint8Array<ArrayBuffer>): Field | undefined {
    const gl = canvas.getContext('webgl2', { alpha: false, antialias: false, depth: false, stencil: false, failIfMajorPerformanceCaveat: true, powerPreference: 'high-performance' })
    if (!gl || gl.isContextLost() || drawnByTheProcessor(gl)) return
    const program = gl.createProgram()
    for (const [kind, source] of [[gl.VERTEX_SHADER, VERTEX], [gl.FRAGMENT_SHADER, FRAGMENT]] as const) {
      const shader = gl.createShader(kind)
      if (!shader) return
      gl.shaderSource(shader, source)
      gl.compileShader(shader)
      gl.attachShader(program, shader)
    }
    gl.linkProgram(program)
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      if (import.meta.env.DEV) console.error(gl.getAttachedShaders(program)?.map((s) => gl.getShaderInfoLog(s)).join('\n'))
      return
    }
    return new Field(canvas, gl, program, text)
  }

  private constructor(readonly canvas: HTMLCanvasElement, private gl: WebGL2RenderingContext, private program: WebGLProgram, private text: Uint8Array<ArrayBuffer>) {
    gl.useProgram(program)
    this.at = Object.fromEntries(NAMES.map((n) => [n, gl.getUniformLocation(program, `u${n}`)])) as typeof this.at
    gl.uniform1i(this.at.Atlas, 0)
    gl.uniform1i(this.at.Text, 1)
    gl.uniform1i(this.at.Mask, 2)
    gl.uniform1i(this.at.Lit, 3)
    gl.bindVertexArray(gl.createVertexArray())
    gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1)

    this.texture(0, gl.LINEAR_MIPMAP_LINEAR, gl.LINEAR)
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.R8, gl.RED, gl.UNSIGNED_BYTE, atlas())
    gl.generateMipmap(gl.TEXTURE_2D)

    this.texture(1, gl.NEAREST, gl.NEAREST)
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.R8, WIDTH, ROWS + FAILURES, 0, gl.RED, gl.UNSIGNED_BYTE, text)

    this.texture(3, gl.NEAREST, gl.NEAREST)
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.R8, WIDTH, ROWS + FAILURES, 0, gl.RED, gl.UNSIGNED_BYTE, new Uint8Array(text.length))

    this.texture(2, gl.LINEAR, gl.LINEAR)
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 1, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, new Uint8Array(4))
    this.colours()
  }

  private texture(unit: number, min: number, mag: number) {
    const { gl } = this
    gl.activeTexture(gl.TEXTURE0 + unit)
    gl.bindTexture(gl.TEXTURE_2D, gl.createTexture())
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, min)
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, mag)
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE)
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE)
  }

  /** Reads the colours of the theme from the canvas element. */
  colours() {
    const style = getComputedStyle(this.canvas)
    const c = document.createElement('canvas').getContext('2d', { willReadFrequently: true })!
    const set = (at: WebGLUniformLocation | null, colour: string) => {
      c.fillStyle = colour
      c.fillRect(0, 0, 1, 1)
      const [r, g, b] = c.getImageData(0, 0, 1, 1).data
      this.gl.uniform3f(at, r! / 255, g! / 255, b! / 255)
    }
    set(this.at.Ink, style.color)
    set(this.at.Paper, style.backgroundColor)
    set(this.at.Alarm, style.caretColor)
  }

  /** Replaces the lines on the wall. */
  write(text: Uint8Array<ArrayBuffer>) {
    this.text = text
    this.fill(1, text)
    const again = this.lit
    this.lit = ''
    this.find(again)
  }

  /** Lights up every line that has this text. '' keeps the last ones, for the time they need to fade. */
  find(what: string) {
    if (!what || what === this.lit) return
    this.lit = what
    this.fill(3, search(this.text, what))
  }

  private fill(unit: number, bytes: Uint8Array<ArrayBuffer>) {
    const { gl } = this
    gl.activeTexture(gl.TEXTURE0 + unit)
    gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, WIDTH, ROWS + FAILURES, gl.RED, gl.UNSIGNED_BYTE, bytes)
  }

  /** `letters` draws the headline in red and `clear` the places without letters in green, in CSS pixels. */
  resize(width: number, height: number, letters: (c: CanvasRenderingContext2D) => void, clear: (c: CanvasRenderingContext2D) => void) {
    this.width = width
    this.height = height
    this.fit()
    this.painted = undefined
    this.engrave(letters, clear)
    this.swapped = 0
  }

  /** Draws a headline. The one before it turns into it. */
  engrave(letters: (c: CanvasRenderingContext2D) => void, clear: (c: CanvasRenderingContext2D) => void) {
    const { gl, width, height } = this
    const scale = Math.min(2, 4096 / Math.max(width, height))
    const make = () => {
      const canvas = document.createElement('canvas')
      canvas.width = Math.round(width * scale)
      canvas.height = Math.round(height * scale)
      const c = canvas.getContext('2d')!
      c.scale(canvas.width / width, canvas.height / height)
      return c
    }
    const now = make()
    letters(now)
    const all = this.painted?.canvas.getContext('2d') ?? make()
    all.save()
    all.resetTransform()
    const { canvas } = all
    all.globalCompositeOperation = 'source-over'
    all.fillStyle = '#000'
    all.fillRect(0, 0, canvas.width, canvas.height)
    all.globalCompositeOperation = 'lighter'
    if (this.painted) {
      // The old letters are red. This turns them blue.
      const old = this.painted.letters.getContext('2d')!
      old.save()
      old.resetTransform()
      old.globalCompositeOperation = 'source-in'
      old.fillStyle = '#00f'
      old.fillRect(0, 0, canvas.width, canvas.height)
      old.restore()
      all.drawImage(this.painted.letters, 0, 0)
    }
    all.drawImage(now.canvas, 0, 0)
    all.restore()
    all.save()
    all.globalCompositeOperation = 'lighter'
    clear(all)
    all.restore()
    this.painted = { canvas, letters: now.canvas }
    this.swapped = performance.now()
    gl.activeTexture(gl.TEXTURE2)
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, canvas)
  }

  private fit() {
    this.canvas.width = Math.round(this.width * this.sharp)
    this.canvas.height = Math.round(this.height * this.sharp)
    this.gl.viewport(0, 0, this.canvas.width, this.canvas.height)
  }

  /** Draws fewer pixels when the graphics card cannot keep up. */
  private pace(now: number) {
    const took = now - this.last
    this.last = now
    // A longer pause means that nobody was looking.
    if (took > 2000) return
    this.frames++
    this.spent += took
    if (took > 24) this.slow++
    if (this.frames < 60 && this.spent < 1500) return
    if (this.slow > this.frames / 2 && this.sharp > 0.5) {
      this.sharp = Math.max(0.5, this.sharp * 0.75)
      this.fit()
    }
    this.frames = this.slow = this.spent = 0
  }

  draw(s: Scene) {
    const { gl, at } = this
    this.pace(performance.now())
    gl.uniform2f(at.View, this.width, this.height)
    gl.uniform1f(at.Scale, this.canvas.width / this.width)
    gl.uniform1f(at.Time, s.time)
    gl.uniform1f(at.Print, s.print)
    gl.uniform2f(at.Cell, s.cell, (s.cell / ADVANCE) * LEADING)
    gl.uniform2f(at.CellBig, s.cellBig, (s.cellBig / ADVANCE) * LEADING)
    gl.uniform3f(at.Stop, ...s.stop)
    gl.uniform2f(at.Anchor, ...s.anchor)
    gl.uniform1f(at.Zoom, s.zoom)
    gl.uniform1f(at.ZoomEnd, s.zoomEnd)
    gl.uniform1f(at.Swap, Math.min(1, (performance.now() - this.swapped) / 260))
    gl.uniform1f(at.Focus, s.focus)
    gl.uniform1f(at.Travel, s.travel)
    gl.uniform2f(at.Bend, ...s.bend)
    gl.uniform1f(at.Exit, s.exit)
    gl.uniform3fv(at.Shock, [0, 1, 2].flatMap((i) => s.shocks[i] ?? [0, 0, -1]))
    gl.uniform4f(at.Hole, ...s.hole)
    gl.uniform1f(at.Wall, s.wall)
    gl.uniform1f(at.Wipe, s.wipe)
    gl.uniform1f(at.Cipher, s.cipher ? 1 : 0)
    gl.uniform4f(at.Loupe, ...s.loupe)
    gl.uniform2f(at.Gaze, ...s.gaze)
    gl.uniform1f(at.Sway, s.sway)
    gl.uniform1f(at.Blink, s.blink)
    gl.uniform1f(at.Show, s.show)
    gl.drawArrays(gl.TRIANGLES, 0, 3)
  }

  close() {
    this.gl.deleteProgram(this.program)
  }
}
