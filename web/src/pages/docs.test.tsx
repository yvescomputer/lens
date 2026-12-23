import { readdirSync, readFileSync } from 'node:fs'
import { isValidElement, type ReactElement, type ReactNode } from 'react'
import { expect, test } from 'vitest'

// The router listens for the browser's back button as soon as it is imported.
Object.assign(globalThis, { addEventListener: () => {} })
const { headings, Markdown, parse } = await import('./markdown')
const { readIndex, readPassages, search } = await import('./docs-index')

test('reads the page list out of llms.txt', () => {
  const text = '# Lens\n\n> About\n\n- MCP server: https://x.example/mcp. Setup: https://x.example/docs/agents.md.\n\n## Start\n\n- [Quickstart](https://x.example/docs/quickstart.md): Two minutes.\n\n## Send logs\n\n- [.NET](https://x.example/docs/dotnet.md): NuGet: later.\n'
  expect(readIndex(text)).toEqual([
    { name: 'Start', pages: [{ title: 'Quickstart', slug: 'quickstart', description: 'Two minutes.' }] },
    { name: 'Send logs', pages: [{ title: '.NET', slug: 'dotnet', description: 'NuGet: later.' }] },
  ])
})

const full = `Lens docs

---
Source: https://x.example/docs/limits

# Limits

Quotas and sizes.

## Free quota

5 GB per month. After that the code is \`quota_exceeded\`.

\`\`\`sh
# a comment, not a heading
\`\`\`

---
Source: https://x.example/docs/http

# HTTP

Errors mention the quota too.
`

test('finds passages and links to their heading', () => {
  const passages = readPassages(full)
  expect(passages.map((p) => [p.slug, p.page, p.heading])).toEqual([['limits', 'Limits', ''], ['limits', 'Limits', 'Free quota'], ['http', 'HTTP', '']])
  const [first, second] = search(passages, 'quota exceeded')
  expect(second).toBeUndefined()
  expect(first).toMatchObject({ href: '/docs/limits#free-quota', page: 'Limits' })
  expect(search(passages, 'mention')[0]!.excerpt.join('')).toBe('Errors mention the quota too.')
  expect(search(passages, 'quota')).toHaveLength(3)
  expect(search(passages, 'quota nothing')).toEqual([])
  expect(search(passages, '  ')).toEqual([])
})

/** Type names and props of everything a component renders, without a DOM. */
function flatten(node: ReactNode, out: ReactElement<Record<string, unknown>>[] = []): ReactElement<Record<string, unknown>>[] {
  if (Array.isArray(node)) node.forEach((n) => flatten(n as ReactNode, out))
  else if (isValidElement<Record<string, unknown>>(node)) {
    out.push(node)
    flatten(node.props.children as ReactNode, out)
  }
  return out
}

test('HTML and script links in markdown stay text', () => {
  const all = flatten(Markdown({ tokens: parse('<img src=x onerror=alert(1)>\n\nhello [link](javascript:alert) <b>bold</b>') }))
  expect(all.some((e) => ['img', 'b', 'a'].includes(String(e.type)))).toBe(false)
  expect(all.every((e) => !('dangerouslySetInnerHTML' in e.props))).toBe(true)
})

test('every page of the docs parses into tokens the renderer knows', () => {
  const dir = new URL('../../../docs/site/', import.meta.url)
  const known = new Set(['heading', 'paragraph', 'text', 'code', 'blockquote', 'list', 'list_item', 'table', 'hr', 'space', 'def', 'strong', 'em', 'del', 'codespan', 'link', 'br', 'escape'])
  for (const file of readdirSync(dir).filter((f) => f.endsWith('.md'))) {
    const body = readFileSync(new URL(file, dir), 'utf8').replace(/^---\n.*?\n---\n/s, '')
    const visit = (tokens: ReturnType<typeof parse> | never[]) => {
      for (const t of tokens) {
        expect(known, `${file}: ${t.raw.slice(0, 60)}`).toContain(t.type)
        if ('tokens' in t && t.tokens) visit(t.tokens as never)
      }
    }
    visit(parse(body))
    const ids = headings(parse(body)).map((h) => h.id)
    expect(new Set(ids).size, `${file} has two headings with the same address`).toBe(ids.length)
  }
})
