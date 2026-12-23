// Serves docs/site/*.md the way internal/webui does.
import { readdirSync, readFileSync } from 'node:fs'
import type { Connect } from 'vite'

const DIR = new URL('../../docs/site/', import.meta.url)

interface Page {
  slug: string
  title: string
  description: string
  section: string
  order: number
  body: string
}

function pages(): Page[] {
  return readdirSync(DIR)
    .filter((f) => f.endsWith('.md'))
    .map((f) => {
      const [, head = '', body = ''] = /^---\n(.*?)\n---\n(.*)$/s.exec(readFileSync(new URL(f, DIR), 'utf8')) ?? []
      const meta = Object.fromEntries(head.split('\n').map((l) => [l.slice(0, l.indexOf(':')).trim(), l.slice(l.indexOf(':') + 1).trim()]))
      return { slug: f.slice(0, -3), title: meta.title ?? f, description: meta.description ?? '', section: meta.section ?? 'Docs', order: Number(meta.order) || 0, body: body.trim() + '\n' }
    })
    .sort((a, b) => a.order - b.order)
}

const markdown = (p: Page) => `# ${p.title}\n\n${p.body}`

function index(origin: string): string {
  let section = ''
  let out = '# Lens\n\n> Lens is an open source log platform for people and their agents.\n'
  for (const p of pages()) {
    if (p.section !== section) out += `\n## ${(section = p.section)}\n\n`
    out += `- [${p.title}](${origin}/docs/${p.slug}.md): ${p.description}\n`
  }
  return out
}

export const docsRoutes: Connect.NextHandleFunction = (req, res, next) => {
  const path = (req.url ?? '').split('?')[0]!
  const origin = `http://${req.headers.host}`
  const send = (text: string, type = 'text/markdown') => {
    res.setHeader('Content-Type', `${type}; charset=utf-8`)
    res.end(text)
  }
  if (path === '/llms.txt') return send(index(origin), 'text/plain')
  if (path === '/llms-full.txt') return send(pages().map((p) => `\n\n---\nSource: ${origin}/docs/${p.slug}\n\n${markdown(p)}`).join(''), 'text/plain')
  const slug = /^\/docs\/([\w-]+)\.md$/.exec(path)?.[1]
  if (!slug) return next()
  const page = pages().find((p) => p.slug === slug)
  if (page) return send(markdown(page))
  res.statusCode = 404
  res.end('Not found.')
}
