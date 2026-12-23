import { fieldRef, literal } from './edit'
import { lex, type Token } from './lex'
import { AGGREGATES, FUNCTIONS, OPERATORS, PREDICATES, type RefItem } from './reference'

export interface FieldInfo {
  name: string
  type: string
  examples?: string[]
}

export interface Completion {
  label: string
  /** Text to insert; `$` marks where the cursor goes. */
  insert: string
  detail: string
  kind: 'operator' | 'field' | 'value' | 'function' | 'predicate' | 'dataset' | 'keyword'
}

export interface Completions {
  from: number
  to: number
  items: Completion[]
}

const COMPARE = /^(==|!=|=~|!~|<=?|>=?|!?(contains|has|startswith|endswith|in|in~)|contains_cs)$/
const LEVELS = ['error', 'warn', 'info', 'debug', 'fatal', 'trace']
const TAKES_COLUMNS = new Set(['project', 'project-away', 'project-rename', 'distinct', 'sort', 'order', 'top'])

const from = (kind: Completion['kind']) => (r: RefItem): Completion => ({ label: r.name, insert: r.insert ?? r.name, detail: r.doc, kind })
const keyword = (label: string, detail: string, insert = `${label} `): Completion => ({ label, insert, detail, kind: 'keyword' })

function typeLabel(f: FieldInfo): string {
  const sample = f.examples?.slice(0, 2).join(', ')
  return sample ? `${f.type}  ${sample}` : f.type
}

export function complete(text: string, cursor: number, datasets: string[], fields: FieldInfo[]): Completions {
  const tokens = lex(text)
  const at = tokens.find((t) => t.start < cursor && cursor <= t.end)
  const none = { from: cursor, to: cursor, items: [] }
  if (at?.kind === 'comment') return none

  // The word being typed, including the dotted path before it.
  const inString = at && (at.kind === 'string' || at.kind === 'bad') && (at.kind === 'bad' || cursor < at.end)
  let first = cursor
  if (inString) first = at.start
  else if (at?.kind === 'ident' || at?.text === '.') {
    first = at.start
    while (/[\w.$@]/.test(text[first - 1] ?? '')) first--
  } else if (at?.kind === 'op' && /^![a-z]/.test(at.text)) first = at.start
  const to = inString ? at.end : cursor
  const partial = text.slice(first, cursor)

  const solid = tokens.filter((t) => t.end <= first && t.kind !== 'space' && t.kind !== 'comment')
  const pipe = solid.findLastIndex((t) => t.kind === 'pipe')
  const stage = solid.slice(pipe + 1)
  const rank = (items: Completion[], needle = partial) => ({ from: first, to, items: match(items, needle) })

  if (pipe < 0) {
    if (stage.length === 0 || (stage.length === 1 && stage[0]!.text === '[')) {
      const start = stage[0]?.start ?? first
      const closed = text[to] === ']' ? to + 1 : to
      return {
        from: start,
        to: closed,
        items: match(datasets.map((d): Completion => ({ label: d, insert: `['${d}']`, detail: 'dataset', kind: 'dataset' })), partial.replace(/^['"]|['"]$/g, '')),
      }
    }
    return inString ? none : rank([keyword('|', 'next step', '| ')])
  }

  const op = stage[0]
  if (!op) return inString ? none : rank(OPERATORS.filter((o) => o.name !== 'filter' && o.name !== 'limit' && o.name !== 'order').map(from('operator')))

  const prev = stage.at(-1)!
  const columns = [...madeUp(solid), ...fields.map((f): Completion => ({ label: f.name, insert: fieldRef(f.name), detail: typeLabel(f), kind: 'field' }))]
  const functions = FUNCTIONS.map(from('function'))

  // A value: after `field ==`, or inside `field in ( ... `.
  const compared = comparedField(stage)
  if (compared) return rank(values(compared, fields), partial.replace(/^["']/, '').replace(/["']$/, ''))
  if (inString) return none

  if (op.text === 'sort' || op.text === 'order') {
    if (stage.length === 1) return rank([keyword('by', 'then a column')])
    if (prev.text === 'by' || prev.text === ',') return rank(columns)
    return rank([keyword('desc', 'largest or newest first'), keyword('asc', 'smallest or oldest first'), keyword('|', 'next step', '| ')])
  }
  if (op.text === 'top' && !stage.some((t) => t.text === 'by')) return rank(prev.kind === 'number' ? [keyword('by', 'then a column')] : [])
  if (TAKES_COLUMNS.has(op.text)) return prev === op || prev.text === ',' || prev.text === 'by' || prev.text === '=' ? rank([...columns, ...(op.text === 'project' ? functions : [])]) : rank([keyword('|', 'next step', '| ')])
  if (op.text === 'summarize') {
    const open = depth(stage)
    if (open > 0) return rank([...columns, ...functions])
    if (stage.some((t) => t.text === 'by')) {
      if (prev.text !== 'by' && prev.text !== ',' && prev.text !== '=') return rank([keyword('|', 'next step', '| ')])
      return rank([
        { label: 'bin_auto(_time)', insert: 'bin_auto(_time)', detail: 'over time', kind: 'function' },
        { label: 'bin(_time, 5m)', insert: 'bin(_time, 5m)', detail: 'over time, fixed step', kind: 'function' },
        ...columns,
      ])
    }
    if (prev === op || prev.text === ',' || prev.text === '=') return rank(AGGREGATES.map(from('function')))
    return rank([keyword('by', 'group by a field'), keyword('|', 'next step', '| ')])
  }
  if (op.text === 'where' || op.text === 'filter') {
    if (prev === op || ['and', 'or', 'not', '('].includes(prev.text) || prev.text === ',') return rank([...columns, ...functions])
    if (endsWithField(stage)) return rank(PREDICATES.map(from('predicate')))
    return rank([keyword('and', 'both must hold'), keyword('or', 'one is enough'), keyword('|', 'next step', '| ')])
  }
  if (op.text === 'extend') return prev === op || prev.text === ',' ? none : rank([...columns, ...functions])
  return none
}

function depth(tokens: Token[]): number {
  return tokens.reduce((n, t) => n + (t.text === '(' ? 1 : t.text === ')' ? -1 : 0), 0)
}

function endsWithField(stage: Token[]): boolean {
  const last = stage.at(-1)!
  if (last.text === ']') return true
  if (last.kind !== 'ident') return false
  // `where a == b`: b is an operand, not a field waiting for a predicate.
  let i = stage.length - 1
  while (stage[i - 1]?.text === '.') i -= 2
  return !COMPARE.test(stage[i - 1]?.text ?? '')
}

function comparedField(stage: Token[]): string | undefined {
  let i = stage.length - 1
  if (stage[i]?.text === ',' || stage[i]?.text === '(') {
    while (i > 0 && !/^!?in~?$/.test(stage[i]!.text)) {
      if (stage[i]!.text === ')') return
      i--
    }
  }
  if (i < 1 || !COMPARE.test(stage[i]!.text)) return
  let start = i - 1
  while (stage[start - 1]?.text === '.') start -= 2
  return stage.slice(start, i).map((t) => t.text).join('')
}

function values(field: string, fields: FieldInfo[]): Completion[] {
  const info = fields.find((f) => f.name === field)
  const samples = field === 'level' ? LEVELS : (info?.examples ?? [])
  const bare = info && ['long', 'real', 'bool'].includes(info.type)
  const out = samples.map((v): Completion => ({ label: v, insert: bare ? v : literal(v), detail: 'seen value', kind: 'value' }))
  if (field === '_time') return ['1h', '15m', '24h'].map((d): Completion => ({ label: `ago(${d})`, insert: `ago(${d})`, detail: 'relative time', kind: 'function' }))
  return out
}

/** Names introduced earlier in the query by `x = ...`. */
function madeUp(tokens: Token[]): Completion[] {
  const names = tokens.filter((t, i) => t.kind === 'ident' && tokens[i + 1]?.text === '=' && tokens[i - 1]?.text !== '.').map((t) => t.text)
  return [...new Set(names)].map((n) => ({ label: n, insert: n, detail: 'from this query', kind: 'field' }))
}

function match(items: Completion[], needle: string): Completion[] {
  const n = needle.toLowerCase()
  if (!n) return items.slice(0, 60)
  const score = (c: Completion) => {
    const l = c.label.toLowerCase()
    if (l === n) return 0
    if (l.startsWith(n)) return 1
    if (l.split(/[._-]/).some((p) => p.startsWith(n))) return 2
    return l.includes(n) ? 3 : 9
  }
  return items
    .map((c, i) => [score(c), i, c] as const)
    .filter(([s]) => s < 9)
    .sort((a, b) => a[0] - b[0] || a[1] - b[1])
    .slice(0, 40)
    .map(([, , c]) => c)
}

/** Applies a completion and says where the cursor belongs afterwards. */
export function applyCompletion(text: string, c: Completions, item: Completion): { text: string; cursor: number } {
  const hole = item.insert.indexOf('$')
  const insert = item.insert.replace('$', '')
  return {
    text: text.slice(0, c.from) + insert + text.slice(c.to),
    cursor: c.from + (hole < 0 ? insert.length : hole),
  }
}
