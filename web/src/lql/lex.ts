// A forgiving LQL tokenizer. It never throws: the server is the judge of correctness,
// this only has to be good enough to colour, complete and edit a query while it is typed.

import { OPERATORS, WORDS } from './reference'

export type TokenKind = 'space' | 'comment' | 'string' | 'number' | 'ident' | 'pipe' | 'punct' | 'op' | 'bad'

export interface Token {
  kind: TokenKind
  text: string
  start: number
  end: number
}

const RULES: [TokenKind, RegExp][] = [
  ['space', /\s+/y],
  ['comment', /\/\/[^\n]*/y],
  ['string', /@?"(?:[^"\\\n]|\\.)*"|@?'(?:[^'\\\n]|\\.)*'/y],
  ['bad', /@?["'][^\n]*/y],
  ['number', /\d+(?:\.\d+)?(?:ms|us|ns|[smhdw]\b|[eE][+-]?\d+)?/y],
  ['op', /==|!=|=~|!~|<=|>=|<|>|=|!(?=[a-zA-Z])/y],
  ['ident', /[A-Za-z_$@][\w$@]*/y],
  ['pipe', /\|/y],
  ['punct', /\.\.|[()[\]{},.*+\-/%:;]/y],
]

export function lex(text: string): Token[] {
  const out: Token[] = []
  let i = 0
  while (i < text.length) {
    let hit: Token | undefined
    for (const [kind, re] of RULES) {
      re.lastIndex = i
      const m = re.exec(text)
      if (m) {
        hit = { kind, text: m[0], start: i, end: i + m[0].length }
        break
      }
    }
    hit ??= { kind: 'bad', text: text[i]!, start: i, end: i + 1 }
    out.push(hit)
    i = hit.end
  }
  // `!in`, `!contains`, `in~`, `project-away`: glue the pieces that read as one word.
  const glued: Token[] = []
  for (let k = 0; k < out.length; k++) {
    const t = out[k]!
    const next = out[k + 1]
    const after = out[k + 2]
    if (t.text === '!' && next?.kind === 'ident') {
      glued.push({ kind: 'op', text: t.text + next.text, start: t.start, end: next.end })
      k++
    } else if (t.text === 'project' && next?.text === '-' && after?.kind === 'ident') {
      glued.push({ kind: 'ident', text: `project-${after.text}`, start: t.start, end: after.end })
      k += 2
    } else {
      glued.push(t)
    }
  }
  return glued.map((t, k): Token => {
    // `in~` arrives as ident + bad "~".
    const n = glued[k + 1]
    return n?.text === '~' && /^!?in$/.test(t.text) ? { ...t, kind: 'op', text: t.text + '~', end: n.end } : t
  }).filter((t, k, all) => !(t.text === '~' && all[k - 1]?.text.endsWith('in~')))
}

export function unquote(text: string): string {
  const verbatim = text.startsWith('@')
  const body = text.slice(verbatim ? 2 : 1, -1)
  if (verbatim) return body
  return body.replace(/\\(u[0-9a-fA-F]{4}|.)/g, (_, e: string) => {
    if (e.length === 5) return String.fromCharCode(parseInt(e.slice(1), 16))
    return { n: '\n', t: '\t', r: '\r' }[e] ?? e
  })
}

export interface Span {
  text: string
  cls: string
}

const operatorNames = new Set(OPERATORS.map((o) => o.name))

/** Tokens with a colour class, covering the text exactly. */
export function highlight(text: string): Span[] {
  const tokens = lex(text)
  const solid = tokens.filter((t) => t.kind !== 'space' && t.kind !== 'comment')
  return tokens.map((t) => {
    if (t.kind !== 'ident') return { text: t.text, cls: t.kind === 'op' && /[a-z]/.test(t.text) ? 'word' : t.kind }
    const i = solid.indexOf(t)
    const prev = solid[i - 1]
    if (prev?.kind === 'pipe' && operatorNames.has(t.text)) return { text: t.text, cls: 'stage' }
    if (prev?.text !== '.' && WORDS.has(t.text)) return { text: t.text, cls: 'word' }
    if (solid[i + 1]?.text === '(') return { text: t.text, cls: 'fn' }
    if (!prev && solid[i + 1]?.kind !== 'op') return { text: t.text, cls: 'source' }
    return { text: t.text, cls: 'field' }
  })
}
