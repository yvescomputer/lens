// A small in-memory LQL evaluator for the landing page demo and the dev mock server.
// It covers the everyday part of the language; the real one lives in internal/lql.
import { ApiError, type Column, type LogEvent, type QueryResult } from '../api'
import { duration } from '../lib/time'
import { source, stages } from '../lql/edit'
import { lex, unquote, type Token } from '../lql/lex'
import { AGGREGATES, FUNCTIONS, OPERATORS } from '../lql/reference'

type Row = Record<string, unknown>
type Expr = (row: Row) => unknown
type Agg = (rows: Row[]) => unknown

export interface Range {
  start: number
  end: number
}

const fail = (message: string, hint: string, position?: number) => new ApiError(400, 'invalid_query', message, hint, position)

function closest(word: string, names: string[]): string {
  const distance = (a: string, b: string) => {
    let row = Array.from({ length: b.length + 1 }, (_, i) => i)
    for (let i = 1; i <= a.length; i++) {
      const next = [i]
      for (let j = 1; j <= b.length; j++) next.push(Math.min(next[j - 1]! + 1, row[j]! + 1, row[j - 1]! + (a[i - 1] === b[j - 1] ? 0 : 1)))
      row = next
    }
    return row[b.length]!
  }
  const best = names.map((n) => [distance(word, n), n] as const).sort((a, b) => a[0] - b[0])[0]
  return best && best[0] <= Math.max(2, word.length / 3) ? best[1] : ''
}

const time = (v: unknown) => (typeof v === 'string' && /^\d{4}-\d\d-\d\dT/.test(v) ? Date.parse(v) : v instanceof Date ? +v : NaN)
const num = (v: unknown) => (typeof v === 'number' ? v : typeof v === 'boolean' ? Number(v) : v === null || v === undefined || v === '' ? NaN : v instanceof Date ? +v : Number(v))
const str = (v: unknown) => (v === null || v === undefined ? '' : v instanceof Date ? v.toISOString() : typeof v === 'object' ? JSON.stringify(v) : String(v))
const missing = (v: unknown) => v === null || v === undefined

function get(row: Row, path: (string | number)[]): unknown {
  let at: unknown = row
  for (const key of path) {
    if (at === null || typeof at !== 'object') return null
    at = (at as Row)[key]
  }
  return at ?? null
}

function compare(a: unknown, b: unknown): number {
  if (missing(a) || missing(b)) return NaN
  const [ta, tb] = [time(a), time(b)]
  if (!Number.isNaN(ta) && !Number.isNaN(tb)) return ta - tb
  const [na, nb] = [num(a), num(b)]
  if (!Number.isNaN(na) && !Number.isNaN(nb)) return na - nb
  return str(a) < str(b) ? -1 : str(a) > str(b) ? 1 : 0
}

const equal = (a: unknown, b: unknown) => (missing(b) ? missing(a) : !missing(a) && (typeof b === 'number' ? num(a) === b : compare(a, b) === 0))
const word = (needle: string) => new RegExp(`(^|[^\\p{L}\\p{N}_])${needle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}($|[^\\p{L}\\p{N}_])`, 'iu')

export function flat(row: Row): Row {
  const { attrs, ...core } = row
  return { ...(attrs as Row), ...core }
}

class Parser {
  i = 0
  constructor(
    readonly t: Token[],
    readonly range: Range,
    readonly end: number,
  ) {}

  peek = () => this.t[this.i]?.text
  at = () => this.t[this.i]?.start ?? this.end
  done = () => this.i >= this.t.length
  take(text: string): boolean {
    if (this.peek() !== text) return false
    this.i++
    return true
  }
  need(text: string): void {
    if (!this.take(text)) throw fail(`Expected ${text}${this.done() ? ' before the end' : `, found ${this.peek()}`}.`, 'Check the brackets and commas near this spot.', this.at())
  }

  or(): Expr {
    let left = this.and()
    while (this.take('or')) {
      const [a, b] = [left, this.and()]
      left = (r) => !!a(r) || !!b(r)
    }
    return left
  }
  and(): Expr {
    let left = this.predicate()
    while (this.take('and')) {
      const [a, b] = [left, this.predicate()]
      left = (r) => !!a(r) && !!b(r)
    }
    return left
  }
  predicate(): Expr {
    if (this.take('not')) {
      const e = this.predicate()
      return (r) => !e(r)
    }
    const a = this.sum()
    const op = this.peek() ?? ''
    if (/^!?in~?$/.test(op)) {
      this.i++
      this.need('(')
      const items: Expr[] = []
      do items.push(this.sum())
      while (this.take(','))
      this.need(')')
      const fold = op.endsWith('~') ? (v: unknown) => str(v).toLowerCase() : (v: unknown) => v
      return (r) => items.some((x) => equal(fold(a(r)), fold(x(r)))) !== op.startsWith('!')
    }
    if (op === 'between') {
      this.i++
      this.need('(')
      const lo = this.sum()
      this.need('..')
      const hi = this.sum()
      this.need(')')
      return (r) => compare(a(r), lo(r)) >= 0 && compare(a(r), hi(r)) <= 0
    }
    if (op === 'matches') {
      this.i++
      this.need('regex')
      const b = this.sum()
      return (r) => new RegExp(str(b(r))).test(str(a(r)))
    }
    const tests: Record<string, (a: unknown, b: unknown) => boolean> = {
      '==': equal,
      '!=': (x, y) => !equal(x, y),
      '=~': (x, y) => str(x).toLowerCase() === str(y).toLowerCase(),
      '!~': (x, y) => str(x).toLowerCase() !== str(y).toLowerCase(),
      '<': (x, y) => compare(x, y) < 0,
      '<=': (x, y) => compare(x, y) <= 0,
      '>': (x, y) => compare(x, y) > 0,
      '>=': (x, y) => compare(x, y) >= 0,
      contains: (x, y) => str(x).toLowerCase().includes(str(y).toLowerCase()),
      contains_cs: (x, y) => str(x).includes(str(y)),
      startswith: (x, y) => str(x).toLowerCase().startsWith(str(y).toLowerCase()),
      endswith: (x, y) => str(x).toLowerCase().endsWith(str(y).toLowerCase()),
      has: (x, y) => word(str(y)).test(str(x)),
    }
    const positive = tests[op]
    const test = positive ?? (op.startsWith('!') && tests[op.slice(1)])
    if (!test) return a
    this.i++
    const b = this.sum()
    return positive ? (r) => test(a(r), b(r)) : (r) => !test(a(r), b(r))
  }
  sum(): Expr {
    let left = this.product()
    for (;;) {
      const op = this.peek()
      if (op !== '+' && op !== '-') return left
      this.i++
      const [a, b] = [left, this.product()]
      const sign = op === '+' ? 1 : -1
      left = (r) => {
        const v = num(a(r)) + sign * num(b(r))
        return a(r) instanceof Date ? new Date(v) : v
      }
    }
  }
  product(): Expr {
    let left = this.atom()
    for (;;) {
      const op = this.peek()
      if (op !== '*' && op !== '/' && op !== '%') return left
      this.i++
      const [a, b] = [left, this.atom()]
      left = (r) => {
        const [x, y] = [num(a(r)), num(b(r))]
        return op === '*' ? x * y : y === 0 ? null : op === '/' ? x / y : x % y
      }
    }
  }
  atom(): Expr {
    const t = this.t[this.i]
    if (!t) throw fail('The query stops too early.', 'A value or a field is missing here.', this.end)
    if (this.take('(')) {
      const e = this.or()
      this.need(')')
      return e
    }
    if (this.take('-')) {
      const e = this.atom()
      return (r) => -num(e(r))
    }
    this.i++
    if (t.kind === 'bad') throw fail('This text has no closing quote.', `Add ${t.text[0]} at the end of the text.`, t.start)
    if (t.kind === 'string') {
      const s = unquote(t.text)
      return () => s
    }
    if (t.kind === 'number') {
      const n = /[a-z]/.test(t.text) ? duration(t.text) : Number(t.text)
      return () => n
    }
    if (t.text === 'true' || t.text === 'false') return () => t.text === 'true'
    if (t.text === 'null') return () => null
    if (t.kind === 'ident' && this.peek() === '(') return this.call(t)
    if (t.kind === 'ident' || (t.text === '[' && this.t[this.i]?.kind === 'string')) {
      const path = this.path(t)
      return (r) => get(r, path)
    }
    throw fail(`Did not expect ${t.text} here.`, 'Write a field, a value or a function.', t.start)
  }
  path(t: Token): (string | number)[] {
    const path: (string | number)[] = []
    if (t.kind === 'ident') path.push(t.text)
    else {
      path.push(unquote(this.t[this.i++]!.text))
      this.need(']')
    }
    for (;;) {
      if (this.take('.')) path.push(this.t[this.i++]?.text ?? '')
      else if (this.peek() === '[') {
        this.i++
        const k = this.t[this.i++]!
        path.push(k.kind === 'string' ? unquote(k.text) : Number(k.text))
        this.need(']')
      } else return path
    }
  }
  args(): Expr[] {
    this.need('(')
    const out: Expr[] = []
    while (this.peek() !== ')') {
      out.push(this.or())
      if (!this.take(',')) break
    }
    this.need(')')
    return out
  }
  call(t: Token): Expr {
    const a = this.args()
    const arg = (i: number): Expr => {
      const e = a[i]
      if (!e) throw fail(`${t.text} needs ${i + 1} argument${i ? 's' : ''}.`, `See ${t.text} in the query language docs.`, t.start)
      return e
    }
    const floorTo = (v: unknown, size: number) => {
      const at = time(v)
      return Number.isNaN(at) ? (missing(v) ? null : Math.floor(num(v) / size) * size) : new Date(Math.floor(at / size) * size)
    }
    switch (t.text) {
      case 'ago': return (r) => new Date(Date.now() - num(arg(0)(r)))
      case 'now': return () => new Date()
      case 'datetime': return (r) => new Date(str(arg(0)(r)))
      case 'bin': return ((x, s) => (r: Row) => floorTo(x(r), num(s(r))))(arg(0), arg(1))
      case 'bin_auto': {
        const size = duration(['10s', '30s', '1m', '5m', '15m', '1h', '3h', '1d'].find((s) => (this.range.end - this.range.start) / duration(s) <= 60) ?? '1d')
        return ((x) => (r: Row) => floorTo(x(r), size))(arg(0))
      }
      case 'search': return ((x) => (r: Row) => JSON.stringify(r).toLowerCase().includes(str(x(r)).toLowerCase()))(arg(0))
      case 'isnull': return ((x) => (r: Row) => missing(x(r)))(arg(0))
      case 'isnotnull': return ((x) => (r: Row) => !missing(x(r)))(arg(0))
      case 'isempty': return ((x) => (r: Row) => str(x(r)) === '')(arg(0))
      case 'isnotempty': return ((x) => (r: Row) => str(x(r)) !== '')(arg(0))
      case 'tolower': return ((x) => (r: Row) => str(x(r)).toLowerCase())(arg(0))
      case 'toupper': return ((x) => (r: Row) => str(x(r)).toUpperCase())(arg(0))
      case 'strlen': return ((x) => (r: Row) => str(x(r)).length)(arg(0))
      case 'tostring': return ((x) => (r: Row) => str(x(r)))(arg(0))
      case 'toint': case 'tolong': return ((x) => (r: Row) => Math.trunc(num(x(r))))(arg(0))
      case 'toreal': return ((x) => (r: Row) => num(x(r)))(arg(0))
      case 'round': return ((x) => (r: Row) => +num(x(r)).toFixed(a[1] ? num(a[1](r)) : 0))(arg(0))
      case 'coalesce': return (r) => a.map((x) => x(r)).find((v) => !missing(v)) ?? null
      case 'strcat': return (r) => a.map((x) => str(x(r))).join('')
      case 'iff': return ((c, x, y) => (r: Row) => (c(r) ? x(r) : y(r)))(arg(0), arg(1), arg(2))
      case 'hour': return ((x) => (r: Row) => new Date(time(x(r))).getUTCHours())(arg(0))
      case 'startofday': return ((x) => (r: Row) => floorTo(x(r), 864e5))(arg(0))
    }
    const known = FUNCTIONS.some((f) => f.name === t.text)
    if (AGGREGATES.some((f) => f.name === t.text)) throw fail(`${t.text}() only works inside summarize.`, `Write: | summarize ${t.text}(...)`, t.start)
    const near = closest(t.text, FUNCTIONS.map((f) => f.name))
    throw known
      ? fail(`This demo does not have ${t.text}().`, 'The server does. The demo runs a small part of the language in your browser.', t.start)
      : fail(`There is no function ${t.text}().`, near ? `Did you mean ${near}?` : 'See the query language docs for all functions.', t.start)
  }

  aggregate(): [string, Agg] {
    const t = this.t[this.i++]
    if (!t || t.kind !== 'ident' || this.peek() !== '(') throw fail('summarize needs an aggregate.', 'For example count(), avg(duration_ms) or percentile(duration_ms, 95).', t?.start ?? this.end)
    if (!AGGREGATES.some((a) => a.name === t.text)) {
      const near = closest(t.text, AGGREGATES.map((a) => a.name))
      throw fail(`${t.text}() is not an aggregate.`, near ? `Did you mean ${near}?` : 'For example count() or avg(duration_ms).', t.start)
    }
    const from = this.t[this.i + 1]
    const a = this.args()
    const field = from && from.text !== ')' ? from.text : ''
    const x = a[0] ?? (() => null)
    const nums = (rows: Row[]) => rows.map((r) => num(x(r))).filter((n) => !Number.isNaN(n))
    const sorted = (rows: Row[]) => nums(rows).sort((p, q) => p - q)
    const quantile = (s: number[], p: number) => (s.length ? s[Math.min(s.length - 1, Math.floor((p / 100) * s.length))]! : null)
    const extreme = (sign: 1 | -1) => (rows: Row[]) =>
      rows.map(x).filter((v) => !missing(v)).reduce<unknown>((best, v) => (best === null || compare(v, best) * sign > 0 ? v : best), null)
    const aggs: Record<string, Agg> = {
      count: (rows) => rows.length,
      countif: (rows) => rows.filter((r) => x(r)).length,
      sum: (rows) => nums(rows).reduce((p, q) => p + q, 0),
      avg: (rows) => ((s) => (s.length ? s.reduce((p, q) => p + q, 0) / s.length : null))(nums(rows)),
      min: extreme(-1),
      max: extreme(1),
      dcount: (rows) => new Set(rows.map(x).filter((v) => !missing(v)).map(str)).size,
      percentile: (rows) => quantile(sorted(rows), num(a[1]?.({}) ?? 50)),
      rate: (rows) => rows.length / ((this.range.end - this.range.start) / 1000),
      take_any: (rows) => rows.map(x).find((v) => !missing(v)) ?? null,
      make_set: (rows) => [...new Set(rows.map(x))].slice(0, 100),
      make_list: (rows) => rows.map(x).slice(0, 100),
      topk: (rows) => {
        const n = new Map<unknown, number>()
        for (const r of rows) n.set(x(r), (n.get(x(r)) ?? 0) + 1)
        return [...n].sort((p, q) => q[1] - p[1]).slice(0, num(a[1]?.({}) ?? 5)).map(([value, c]) => ({ value, count: c }))
      },
    }
    const agg = aggs[t.text]
    if (!agg) throw fail(`This demo does not have ${t.text}().`, 'The server does. The demo runs a small part of the language in your browser.', t.start)
    return [`${t.text}_${field}`, agg]
  }
}

export function compileFilter(filter: string, range: Range): (e: LogEvent) => boolean {
  const tokens = lex(filter).filter((t) => t.kind !== 'space' && t.kind !== 'comment')
  if (!tokens.length) return () => true
  const p = new Parser(tokens, range, filter.length)
  const test = p.or()
  if (!p.done()) throw fail(`Did not expect ${p.peek()} here.`, 'Join conditions with and / or.', p.at())
  return (e) => !!test(flat(e as unknown as Row))
}

const EVENT_COLUMNS: Column[] = [
  ['_time', 'datetime'], ['_id', 'string'], ['level', 'string'], ['service', 'string'], ['message', 'string'], ['trace_id', 'string'], ['span_id', 'string'], ['attrs', 'dynamic'],
].map(([name, type]) => ({ name: name!, type: type! }))

function typeOf(rows: Row[], name: string): string {
  const v = rows.map((r) => r[name]).find((x) => !missing(x))
  if (v instanceof Date || !Number.isNaN(time(v))) return 'datetime'
  if (typeof v === 'number') return rows.every((r) => missing(r[name]) || Number.isInteger(r[name])) ? 'long' : 'real'
  return typeof v === 'boolean' ? 'bool' : typeof v === 'object' ? 'dynamic' : 'string'
}

/** Runs a query over events (oldest first). */
export function run(query: string, events: LogEvent[], range: Range, limit = 1000): QueryResult {
  const started = performance.now()
  const all = stages(query)
  const inRange = events.filter((e) => {
    const t = Date.parse(e._time)
    return t >= range.start && t < range.end
  })
  let whole = true
  let sorted = false
  let columns: string[] = []
  let cap = limit
  let rows: { row: Row; event: LogEvent }[] | Row[] = inRange.map((event) => ({ row: flat(event as unknown as Row), event }))
  const bare = () => (whole ? (rows as { row: Row }[]).map((x) => x.row) : (rows as Row[]))

  for (const st of all.slice(1)) {
    const op = st.tokens[0]
    if (!op) throw fail('There is nothing after this pipe.', 'Add a step such as where, or remove the pipe.', query.lastIndexOf('|'))
    const p = new Parser(st.tokens.slice(1), range, st.end)
    const named = (parse: () => [string, unknown]): [string, unknown] => {
      if (p.t[p.i]?.kind === 'ident' && p.t[p.i + 1]?.text === '=') {
        const name = p.t[p.i]!.text
        p.i += 2
        return [name, parse()[1]]
      }
      return parse()
    }
    const expression = (): [string, unknown] => {
      const from = p.at()
      const e = p.or()
      const text = query.slice(from, p.t[p.i - 1]!.end)
      return [/^bin(_auto)?\(/.test(text) ? text.replace(/^\w+\(\s*([\w.]+).*$/s, '$1') : text, e]
    }
    const list = (parse: () => [string, unknown]) => {
      const out: [string, unknown][] = []
      do out.push(named(parse))
      while (p.take(','))
      return out
    }
    switch (op.text) {
      case 'where': case 'filter': case 'search': {
        const test = op.text === 'search' ? ((x) => (r: Row) => JSON.stringify(r).toLowerCase().includes(str(x(r)).toLowerCase()))(p.sum()) : p.or()
        rows = whole ? (rows as { row: Row; event: LogEvent }[]).filter((x) => test(x.row)) : (rows as Row[]).filter(test)
        break
      }
      case 'extend': {
        const list_ = list(expression) as [string, Expr][]
        const add = (r: Row) => Object.fromEntries(list_.map(([n, e]) => [n, e(r)]))
        if (whole) rows = (rows as { row: Row; event: LogEvent }[]).map((x) => ({ row: { ...x.row, ...add(x.row) }, event: { ...x.event, attrs: { ...x.event.attrs, ...add(x.row) } } }))
        else {
          rows = (rows as Row[]).map((r) => ({ ...r, ...add(r) }))
          columns = [...new Set([...columns, ...list_.map(([n]) => n)])]
        }
        break
      }
      case 'project': case 'distinct': {
        const items = list(expression) as [string, Expr][]
        columns = items.map(([n]) => n)
        let out = bare().map((r) => Object.fromEntries(items.map(([n, e]) => [n, e(r)])))
        if (op.text === 'distinct') out = [...new Map(out.map((r) => [JSON.stringify(r), r])).values()]
        rows = out
        whole = false
        break
      }
      case 'summarize': {
        const aggs: [string, Agg][] = []
        while (!p.done() && p.peek() !== 'by') {
          aggs.push(named(() => p.aggregate()) as [string, Agg])
          if (!p.take(',')) break
        }
        const keys = p.take('by') ? (list(expression) as [string, Expr][]) : []
        const groups = new Map<string, { key: unknown[]; rows: Row[] }>()
        for (const r of bare()) {
          const key = keys.map(([, e]) => e(r))
          const id = JSON.stringify(key)
          const g = groups.get(id) ?? { key, rows: [] }
          g.rows.push(r)
          groups.set(id, g)
        }
        if (!keys.length && !groups.size) groups.set('', { key: [], rows: [] })
        columns = [...keys.map(([n]) => n), ...aggs.map(([n]) => n)]
        rows = [...groups.values()].map((g) => Object.fromEntries([...keys.map(([n], i) => [n, g.key[i]] as const), ...aggs.map(([n, a]) => [n, a(g.rows)] as const)]))
        whole = false
        break
      }
      case 'count':
        rows = [{ count: rows.length }]
        columns = ['count']
        whole = false
        break
      case 'sort': case 'order': case 'top': {
        const n = op.text === 'top' ? Number(p.t[p.i++]?.text) : Infinity
        p.need('by')
        const keys: [Expr, number][] = []
        do {
          const e = p.sum()
          keys.push([e, p.take('asc') ? 1 : (p.take('desc'), -1)])
        } while (p.take(','))
        const order = (a: Row, b: Row) => {
          for (const [e, dir] of keys) {
            const c = compare(e(a), e(b))
            if (Number.isNaN(c)) return missing(e(a)) ? 1 : -1
            if (c) return c * dir
          }
          return 0
        }
        rows = whole ? (rows as { row: Row; event: LogEvent }[]).toSorted((a, b) => order(a.row, b.row)) : (rows as Row[]).toSorted(order)
        rows = rows.slice(0, n) as typeof rows
        sorted = true
        break
      }
      case 'take': case 'limit':
        cap = Math.min(cap, Number(p.t[p.i++]?.text))
        break
      default: {
        const near = closest(op.text, OPERATORS.map((o) => o.name))
        throw OPERATORS.some((o) => o.name === op.text)
          ? fail(`This demo does not have ${op.text}.`, 'The server does. The demo runs a small part of the language in your browser.', op.start)
          : fail(`Unknown operator "${op.text}".`, near ? `Did you mean ${near}?` : 'Start with where, summarize, project, sort or take.', op.start)
      }
    }
    if (!p.done()) throw fail(`Did not expect ${p.peek()} here.`, 'Join conditions with and / or, and start a new step with |.', p.at())
  }
  if (whole && !sorted) rows = (rows as []).toReversed()

  const picked = rows.slice(0, cap)
  const cols = whole ? EVENT_COLUMNS : columns.map((name) => ({ name, type: typeOf(picked as Row[], name) }))
  const value = (v: unknown) => (v instanceof Date ? v.toISOString() : (v ?? null))
  return {
    dataset: source(query),
    start: new Date(range.start).toISOString(),
    end: new Date(range.end).toISOString(),
    columns: cols,
    rows: whole
      ? (picked as { event: LogEvent }[]).map(({ event }) => cols.map((c) => (event as unknown as Row)[c.name] ?? null))
      : (picked as Row[]).map((r) => cols.map((c) => value(r[c.name]))),
    truncated: rows.length > cap,
    stats: { elapsed_ms: +(performance.now() - started).toFixed(1), rows_scanned: inRange.length, bytes_scanned: inRange.length * 96, segments: 3 },
  }
}
