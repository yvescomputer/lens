// Point-and-click edits of a query's text. Everything works on offsets into the
// original string, so what the person typed (spacing, comments, order) survives.
import { lex, unquote, type Token } from './lex'

export type Literal = string | number | boolean | null

export interface Stage {
  op: string
  /** Offset of the stage's first token; the source stage starts at the source. */
  start: number
  end: number
  tokens: Token[]
}

export interface Clause {
  field: string
  op: string
  values: Literal[]
  start: number
  end: number
  stage: number
}

const FILTERS = new Set(['where', 'filter', 'search'])
const AGGREGATE = new Set(['summarize', 'count', 'distinct'])

export function stages(query: string): Stage[] {
  const solid = lex(query).filter((t) => t.kind !== 'space' && t.kind !== 'comment')
  const groups: Token[][] = [[]]
  let depth = 0
  for (const t of solid) {
    if ('([{'.includes(t.text)) depth++
    if (')]}'.includes(t.text)) depth = Math.max(0, depth - 1)
    if (t.kind === 'pipe' && depth === 0) groups.push([])
    else groups.at(-1)!.push(t)
  }
  return groups.map((tokens, i) => ({
    op: i === 0 ? 'source' : (tokens[0]?.text ?? ''),
    start: tokens[0]?.start ?? query.length,
    end: tokens.at(-1)?.end ?? query.length,
    tokens,
  }))
}

export function source(query: string): string {
  const [first] = stages(query)
  const t = first?.tokens ?? []
  if (t[0]?.text === '[' && t[1]?.kind === 'string') return unquote(t[1].text)
  // Dataset names may hold dashes, which lex as separate tokens.
  const text = query.slice(first?.start, first?.end)
  return /^[a-z0-9][a-z0-9_-]*$/.test(text) ? text : ''
}

export function setSource(query: string, dataset: string): string {
  const [first] = stages(query)
  const rest = first && first.tokens.length ? query.slice(first.end) : query
  return sourceText(dataset) + (rest && !/^\s/.test(rest) ? ' ' : '') + rest
}

export const sourceText = (dataset: string) => `['${dataset.replace(/['\\]/g, '\\$&')}']`

/** Turns whatever was typed into a full query: plain words become a text search. */
export function normalize(input: string, dataset: string): string {
  const text = input.trim()
  if (!text) return sourceText(dataset)
  if (text.startsWith('|')) return `${sourceText(dataset)}\n${text}`
  if (text.startsWith('[')) return searchAfterSource(text)
  const parts = stages(text)
  if (parts.length > 1 && source(text)) return text
  const word = parts[0]?.tokens[0]?.text ?? ''
  if (/^(where|filter|search|summarize|extend|project|project-away|project-rename|sort|order|top|take|limit|count|distinct|parse)$/.test(word)
    && (word === 'count' ? text === 'count' : parts[0]!.tokens.length > 1 && looksLikeStage(word, parts[0]!.tokens))) {
    return `${sourceText(dataset)}\n| ${text}`
  }
  if (parts.length === 1 && source(text) === dataset) return sourceText(dataset)
  if (/^[\w.]+\s*(==|!=|>=|<=|=~|!~|<|>)\s*\S/.test(text) || /^[\w.]+\s+!?(contains|has|startswith|endswith|in~?|matches|between)\b\s*["'(r]/.test(text)) {
    return `${sourceText(dataset)}\n| where ${text}`
  }
  const phrase = /^"[^"]*"$/.test(text) ? text.slice(1, -1) : text
  return `${sourceText(dataset)}\n| search ${literal(phrase)}`
}

/** `['web'] timeout | take 5`: words typed right behind the source are a search. */
function searchAfterSource(text: string): string {
  const [first] = stages(text)
  const extra = first!.tokens[3]
  if (first!.tokens[2]?.text !== ']' || !extra) return text
  const name = unquote(first!.tokens[1]!.text)
  return normalize(text.slice(extra.start, first!.end), name) + (first!.end < text.length ? '\n' + text.slice(first!.end).trimStart() : '')
}

// "search failed" and "where is my order" are sentences, `search "failed"` is a stage.
function looksLikeStage(word: string, tokens: Token[]): boolean {
  const next = tokens[1]!
  if (word === 'search') return next.kind === 'string'
  if (word === 'where' || word === 'filter') return tokens.some((t) => t.kind === 'op' || t.text === '(' || /^(has|contains|startswith|endswith|in|matches|between)$/.test(t.text))
  if (word === 'take' || word === 'limit' || word === 'top') return next.kind === 'number'
  if (word === 'sort' || word === 'order') return next.text === 'by'
  return true
}

export function literal(v: Literal): string {
  return typeof v === 'string' ? JSON.stringify(v) : String(v)
}

const PLAIN = /^[A-Za-z_][\w]*$/

/** Field path as LQL text. Dots inside an array element are part of the key. */
export function fieldRef(path: string | (string | number)[]): string {
  if (typeof path === 'string') return path
  return path
    .map((k, i) => (typeof k === 'number' ? `[${k}]` : PLAIN.test(k) ? (i ? '.' : '') + k : `['${k.replace(/['\\]/g, '\\$&')}']`))
    .join('')
}

function readField(tokens: Token[], from: number, query: string): number {
  let i = from
  const first = tokens[i]
  if (!first) return from
  if (first.kind === 'ident') i++
  else if (first.text === '[' && tokens[i + 1]?.kind === 'string' && tokens[i + 2]?.text === ']') i += 3
  else return from
  while (i < tokens.length) {
    if (tokens[i]!.text === '.' && tokens[i + 1]?.kind === 'ident') i += 2
    else if (tokens[i]!.text === '[' && tokens[i + 2]?.text === ']' && query[tokens[i]!.start - 1] !== ' ') i += 3
    else break
  }
  return i
}

function readLiteral(tokens: Token[], i: number): [Literal, number] | undefined {
  const t = tokens[i]
  if (!t) return
  if (t.kind === 'string') return [unquote(t.text), i + 1]
  if (t.kind === 'number' && /^[\d.]+$/.test(t.text)) return [Number(t.text), i + 1]
  if (t.text === '-' && tokens[i + 1]?.kind === 'number' && /^[\d.]+$/.test(tokens[i + 1]!.text)) return [-Number(tokens[i + 1]!.text), i + 2]
  if (t.text === 'true' || t.text === 'false') return [t.text === 'true', i + 1]
  if (t.text === 'null') return [null, i + 1]
}

/** Splits a where stage at its top-level `and`s. Undefined when a top-level `or` makes that unsafe. */
function conjuncts(stage: Stage): Token[][] | undefined {
  const parts: Token[][] = [[]]
  let depth = 0
  for (const t of stage.tokens.slice(1)) {
    if ('([{'.includes(t.text)) depth++
    if (')]}'.includes(t.text)) depth--
    if (depth === 0 && t.text === 'or') return
    if (depth === 0 && t.text === 'and') parts.push([])
    else parts.at(-1)!.push(t)
  }
  return parts
}

function readClause(tokens: Token[], query: string, stage: number): Clause | undefined {
  if (!tokens.length) return
  const start = tokens[0]!.start
  const end = tokens.at(-1)!.end
  const fnName = tokens[0]!.text
  if ((fnName === 'isnull' || fnName === 'isnotnull') && tokens[1]?.text === '(') {
    const to = readField(tokens, 2, query)
    if (to > 2 && tokens[to]?.text === ')' && to === tokens.length - 1) {
      return { field: query.slice(tokens[2]!.start, tokens[to - 1]!.end), op: fnName === 'isnull' ? '==' : '!=', values: [null], start, end, stage }
    }
    return
  }
  let i = readField(tokens, 0, query)
  if (i === 0) return
  const field = query.slice(start, tokens[i - 1]!.end)
  const op = tokens[i++]?.text ?? ''
  if (op === 'in' || op === '!in') {
    if (tokens[i++]?.text !== '(') return
    const values: Literal[] = []
    for (;;) {
      const lit = readLiteral(tokens, i)
      if (!lit) return
      values.push(lit[0])
      i = lit[1]
      if (tokens[i]?.text === ',') i++
      else break
    }
    return tokens[i]?.text === ')' && i === tokens.length - 1 ? { field, op, values, start, end, stage } : undefined
  }
  if (!/^(==|!=|=~|!~|<=?|>=?|!?(contains|has|startswith|endswith)|contains_cs)$/.test(op)) return
  const lit = readLiteral(tokens, i)
  return lit && lit[1] === tokens.length ? { field, op, values: [lit[0]], start, end, stage } : undefined
}

/** The simple `field op value` conditions of the leading filter stages, for chips. */
export function clauses(query: string): Clause[] {
  const all = stages(query)
  const out: Clause[] = []
  for (let s = 1; s < all.length && FILTERS.has(all[s]!.op); s++) {
    const st = all[s]!
    if (st.op === 'search') {
      if (st.tokens.length === 2 && st.tokens[1]!.kind === 'string') {
        out.push({ field: '', op: 'search', values: [unquote(st.tokens[1]!.text)], start: st.start, end: st.end, stage: s })
      }
      continue
    }
    for (const part of conjuncts(st) ?? []) {
      const c = readClause(part, query, s)
      if (c) out.push(c)
    }
  }
  return out
}

export function removeClause(query: string, c: Clause): string {
  const st = stages(query)[c.stage]!
  const parts = c.op === 'search' ? undefined : conjuncts(st)
  if (!parts || parts.length < 2) {
    const pipe = query.lastIndexOf('|', st.start)
    return query.slice(0, pipe).trimEnd() + query.slice(st.end)
  }
  const i = parts.findIndex((p) => p[0]?.start === c.start)
  return i === 0
    ? query.slice(0, c.start) + query.slice(parts[1]![0]!.start)
    : query.slice(0, parts[i - 1]!.at(-1)!.end) + query.slice(c.end)
}

function clauseText(field: string, include: boolean, values: Literal[]): string {
  if (values.length > 1) return `${field} ${include ? 'in' : '!in'} (${values.map(literal).join(', ')})`
  const v = values[0]!
  if (v === null) return `${include ? 'isnull' : 'isnotnull'}(${field})`
  return `${field} ${include ? '==' : '!='} ${literal(v)}`
}

const replace = (query: string, c: Clause, text: string) => query.slice(0, c.start) + text + query.slice(c.end)

/**
 * Include or exclude one value of a field. Clicking the same thing twice takes it back;
 * a second value for the same field widens the condition instead of contradicting it.
 */
export function toggleValue(query: string, field: string, value: Literal, include: boolean): string {
  const mine = clauses(query).filter((c) => c.field === field && ['==', '!=', 'in', '!in'].includes(c.op))
  const has = (c: Clause) => c.values.includes(value)
  const same = mine.find((c) => (c.op === '==' || c.op === 'in') === include)
  const opposite = mine.find((c) => (c.op === '==' || c.op === 'in') !== include)

  if (same && has(same)) {
    const rest = same.values.filter((v) => v !== value)
    return rest.length ? replace(query, same, clauseText(field, include, rest)) : removeClause(query, same)
  }
  if (same && value !== null && !same.values.includes(null)) {
    return replace(query, same, clauseText(field, include, [...same.values, value]))
  }
  if (opposite && has(opposite)) {
    const rest = opposite.values.filter((v) => v !== value)
    // Excluding one of several included values is done by dropping it from the list.
    if (rest.length) return replace(query, opposite, clauseText(field, !include, rest))
    return replace(query, opposite, clauseText(field, include, [value]))
  }
  return addCondition(query, clauseText(field, include, [value]))
}

/** Adds `| where condition` after the leading filters, before anything that reshapes rows. */
export function addCondition(query: string, condition: string): string {
  return insertFilterStage(query, `where ${condition}`)
}

export function insertFilterStage(query: string, stage: string): string {
  const all = stages(query)
  let last = 0
  while (last + 1 < all.length && FILTERS.has(all[last + 1]!.op)) last++
  const at = all[last]!.end
  return `${query.slice(0, at)}\n| ${stage}${query.slice(at)}`
}

/** How `value` of `field` is currently treated by the query. */
export function valueState(query: string, field: string, value: Literal): 'in' | 'out' | undefined {
  for (const c of clauses(query)) {
    if (c.field !== field || !c.values.includes(value)) continue
    if (c.op === '==' || c.op === 'in') return 'in'
    if (c.op === '!=' || c.op === '!in') return 'out'
  }
}

/** The query up to and including its leading filters: the events behind any result. */
export function eventsOf(query: string): string {
  const all = stages(query)
  let last = 0
  while (last + 1 < all.length && FILTERS.has(all[last + 1]!.op)) last++
  return query.slice(0, all[last]!.end)
}

/** The leading filters as one boolean expression, for tail, patterns and compare. */
export function filterOf(query: string): string {
  const parts: string[] = []
  const all = stages(query)
  for (let s = 1; s < all.length && FILTERS.has(all[s]!.op); s++) {
    const st = all[s]!
    const rest = st.tokens[1]
    if (!rest) continue
    const body = query.slice(rest.start, st.end)
    parts.push(st.op === 'search' ? `search(${body})` : body)
  }
  if (parts.length < 2) return parts[0] ?? ''
  return parts.map((p) => (/\bor\b/.test(p) ? `(${p})` : p)).join(' and ')
}

/** True when rows are no longer single events. */
export const isAggregate = (query: string) => stages(query).some((s) => AGGREGATE.has(s.op))

export const hasStage = (query: string, ...ops: string[]) => stages(query).some((s) => ops.includes(s.op))

export const append = (query: string, stage: string) => `${query.trimEnd()}\n| ${stage}`

/** One line for menus, titles and links. */
export const oneLine = (query: string) => query.replace(/\s*\n\s*/g, ' ').trim()
