import { describe, expect, it } from 'vitest'
import { addCondition, clauses, eventsOf, fieldRef, filterOf, isAggregate, normalize, removeClause, setSource, source, toggleValue, valueState } from './edit'
import { highlight, lex } from './lex'

const Q = "['web']\n| where level == \"error\"\n| summarize n = count() by service"

describe('source', () => {
  it('reads quoted and bare names', () => {
    expect(source("['my-app'] | take 5")).toBe('my-app')
    expect(source('["web"]')).toBe('web')
    expect(source('my-app | take 5')).toBe('my-app')
    expect(source('hello world')).toBe('')
  })
  it('swaps the dataset and keeps the rest byte for byte', () => {
    expect(setSource(Q, 'api')).toBe(Q.replace("'web'", "'api'"))
    expect(setSource('', 'api')).toBe("['api']")
  })
})

describe('normalize', () => {
  const cases: [string, string][] = [
    ['', "['web']"],
    ['timeout', "['web']\n| search \"timeout\""],
    ['payment timeout', "['web']\n| search \"payment timeout\""],
    ['"exact words"', "['web']\n| search \"exact words\""],
    ['say "hi"', "['web']\n| search \"say \\\"hi\\\"\""],
    ['search failed', "['web']\n| search \"search failed\""],
    ['where is my order', "['web']\n| search \"where is my order\""],
    ['count', "['web']\n| count"],
    ['where level == "error"', "['web']\n| where level == \"error\""],
    ['| take 5', "['web']\n| take 5"],
    ['level == "error"', "['web']\n| where level == \"error\""],
    ['http.status >= 500', "['web']\n| where http.status >= 500"],
    ['message contains "x"', "['web']\n| where message contains \"x\""],
    ['web', "['web']"],
    ["['api'] | take 1", "['api'] | take 1"],
    ["['api'] timeout", "['api']\n| search \"timeout\""],
    ["['api'] slow query | take 1", "['api']\n| search \"slow query\"\n| take 1"],
    ["['api'] where a == 1", "['api']\n| where a == 1"],
    ['api | take 1', 'api | take 1'],
  ]
  it.each(cases)('%s', (input, want) => expect(normalize(input, 'web')).toBe(want))
})

describe('toggleValue', () => {
  it('adds a where stage after the filters and before the summary', () => {
    expect(toggleValue(Q, 'service', 'api', true)).toBe("['web']\n| where level == \"error\"\n| where service == \"api\"\n| summarize n = count() by service")
  })
  it('takes an include back when clicked again', () => {
    const q = "['web'] | take 5"
    expect(toggleValue(toggleValue(q, 'a.b', 3, true), 'a.b', 3, true)).toBe(q)
  })
  it('widens to a list and narrows again', () => {
    let q = toggleValue("['web']", 'level', 'error', true)
    q = toggleValue(q, 'level', 'warn', true)
    expect(q).toBe("['web']\n| where level in (\"error\", \"warn\")")
    expect(toggleValue(q, 'level', 'error', true)).toBe("['web']\n| where level == \"warn\"")
  })
  it('flips include to exclude', () => {
    const q = toggleValue("['web']", 'service', 'api', true)
    expect(toggleValue(q, 'service', 'api', false)).toBe("['web']\n| where service != \"api\"")
  })
  it('drops an excluded value from an included list', () => {
    expect(toggleValue('web | where a in (1, 2)', 'a', 1, false)).toBe('web | where a == 2')
  })
  it('handles null and quotes', () => {
    expect(toggleValue("['web']", 'x', null, false)).toBe("['web']\n| where isnotnull(x)")
    expect(toggleValue("['web']", 'x', 'a "b" \\ c', true)).toBe("['web']\n| where x == \"a \\\"b\\\" \\\\ c\"")
    const q = toggleValue("['web']", 'x', 'a "b" \\ c', true)
    expect(valueState(q, 'x', 'a "b" \\ c')).toBe('in')
  })
  it('never edits inside an or', () => {
    const q = 'web | where a == 1 or b == 2'
    expect(toggleValue(q, 'a', 1, false)).toBe('web | where a == 1 or b == 2\n| where a != 1')
  })
  it('ignores a pipe inside a string', () => {
    expect(toggleValue('web | where m == "a | b"', 'x', 1, true)).toBe('web | where m == "a | b"\n| where x == 1')
  })
})

describe('clauses', () => {
  it('lists simple conditions and skips complex ones', () => {
    const q = 'web | where a == 1 and b.c != "x" and strlen(d) > 4 | search "boom" | where [\'odd key\'].z >= 2 | take 5 | where late == 1'
    expect(clauses(q).map((c) => [c.field, c.op, c.values[0]])).toEqual([['a', '==', 1], ['b.c', '!=', 'x'], ['', 'search', 'boom'], ["['odd key'].z", '>=', 2]])
  })
  it('removes first, middle and only conditions', () => {
    const q = 'web | where a == 1 and b == 2 and c == 3 | take 5'
    const [a, b, c] = clauses(q)
    expect(removeClause(q, a!)).toBe('web | where b == 2 and c == 3 | take 5')
    expect(removeClause(q, b!)).toBe('web | where a == 1 and c == 3 | take 5')
    expect(removeClause(q, c!)).toBe('web | where a == 1 and b == 2 | take 5')
    expect(removeClause('web | where a == 1 | take 5', clauses('web | where a == 1 | take 5')[0]!)).toBe('web | take 5')
  })
})

describe('derived queries', () => {
  it('finds the events behind a summary', () => {
    expect(eventsOf(Q)).toBe("['web']\n| where level == \"error\"")
    expect(isAggregate(Q)).toBe(true)
    expect(isAggregate("['web'] | where a == \"count\" | top 5 by b")).toBe(false)
  })
  it('joins filters into one expression', () => {
    expect(filterOf('web | where a == 1 or b == 2 | where c == 3 | take 1')).toBe('(a == 1 or b == 2) and c == 3')
    expect(filterOf('web | take 1')).toBe('')
  })
  it('adds a condition to a bare source', () => {
    expect(addCondition('web', 'a > 1')).toBe('web\n| where a > 1')
  })
  it('quotes odd keys', () => {
    expect(fieldRef(['http', 'x-y', 'z'])).toBe("http['x-y'].z")
    expect(fieldRef(['odd key', 0])).toBe("['odd key'][0]")
  })
})

describe('lexer', () => {
  it('covers the text exactly, whatever it is', () => {
    for (const q of [Q, 'a !in~ (1) | project-away b', "['x", '§§ "open', '// note\nweb | where t > ago(1h)', 'a in~ ("x")']) {
      expect(lex(q).map((t) => q.slice(t.start, t.end)).join('')).toBe(q)
      expect(highlight(q).map((s) => s.text).join('')).toBe(q)
    }
  })
  it('classes words', () => {
    const cls = Object.fromEntries(highlight(Q).map((s) => [s.text, s.cls]))
    expect(cls).toMatchObject({ where: 'stage', summarize: 'stage', by: 'word', count: 'fn', level: 'field', '"error"': 'string' })
  })
})
