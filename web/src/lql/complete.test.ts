import { expect, it } from 'vitest'
import { applyCompletion, complete } from './complete'

const fields = [
  { name: 'level', type: 'string', examples: ['info'] },
  { name: 'http.status', type: 'long', examples: ['200', '503'] },
  { name: 'service', type: 'string', examples: ['api', 'web'] },
]
/** `|` in the text marks nothing special; `^` is the cursor. */
const at = (s: string) => {
  const cursor = s.indexOf('^')
  const text = s.replace('^', '')
  const c = complete(text, cursor, ['web', 'worker'], fields)
  return { text, c, labels: c.items.map((i) => i.label), pick: (l: string) => applyCompletion(text, c, c.items.find((i) => i.label === l)!) }
}

it('offers datasets at the start', () => {
  expect(at('^').labels).toEqual(['web', 'worker'])
  expect(at("['wo^']").pick('worker').text).toBe("['worker']")
})
it('offers operators after a pipe', () => {
  expect(at("['web'] | wh^").labels[0]).toBe('where')
  expect(at("['web'] | wh^").pick('where')).toEqual({ text: "['web'] | where ", cursor: 16 })
})
it('completes dotted fields as one word', () => {
  expect(at("['web'] | where http.st^").pick('http.status').text).toBe("['web'] | where http.status")
  expect(at("['web'] | where stat^").labels).toContain('http.status')
})
it('offers predicates, then values, then connectors', () => {
  expect(at("['web'] | where service ^").labels).toContain('contains')
  expect(at("['web'] | where service == ^").labels).toEqual(['api', 'web'])
  expect(at("['web'] | where service == \"a^").pick('api').text).toBe("['web'] | where service == \"api\"")
  expect(at("['web'] | where http.status == ^").pick('503').text).toBe("['web'] | where http.status == 503")
  expect(at("['web'] | where service in (\"api\", ^").labels).toEqual(['api', 'web'])
  expect(at("['web'] | where service == \"api\" ^").labels).toEqual(['and', 'or', '|'])
})
it('knows levels without samples', () => {
  expect(at("['web'] | where level == ^").labels).toContain('fatal')
})
it('offers aggregates, then by, then groups', () => {
  expect(at("['web'] | summarize ^").labels[0]).toBe('count')
  expect(at("['web'] | summarize count() ^").labels).toContain('by')
  expect(at("['web'] | summarize count() by ^").labels).toContain('service')
  expect(at("['web'] | summarize percentile(^").labels).toContain('http.status')
})
it('puts the cursor in the hole', () => {
  const r = at("['web'] | summarize cou^").pick('countif')
  expect(r.text.slice(0, r.cursor)).toBe("['web'] | summarize countif(")
})
it('offers columns named earlier', () => {
  expect(at("['web'] | summarize errors = count() by service | sort by err^").labels).toEqual(['errors'])
})
