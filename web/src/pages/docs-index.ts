// Reads the two index files every Lens server offers to language models. People use the same ones.
import { slugOf } from './markdown'

export interface DocLink {
  slug: string
  title: string
  description: string
}

export interface DocSection {
  name: string
  pages: DocLink[]
}

/** The page list out of /llms.txt. */
export function readIndex(text: string): DocSection[] {
  const out: DocSection[] = []
  for (const line of text.split('\n')) {
    const heading = /^## (.+)$/.exec(line)
    if (heading) out.push({ name: heading[1]!, pages: [] })
    const page = /^- \[(.+?)\]\([^)]*\/docs\/([\w-]+)\.md\): ?(.*)$/.exec(line)
    if (page && out.length) out.at(-1)!.pages.push({ title: page[1]!, slug: page[2]!, description: page[3]! })
  }
  return out.filter((s) => s.pages.length)
}

export interface Passage {
  page: string
  slug: string
  heading: string
  text: string
}

/** Splits /llms-full.txt into the passages between headings. */
export function readPassages(text: string): Passage[] {
  const out: Passage[] = []
  for (const part of text.split(/\n---\nSource: /).slice(1)) {
    const slug = /\/docs\/([\w-]+)/.exec(part.slice(0, part.indexOf('\n')))?.[1]
    if (!slug) continue
    let at: Passage = { page: slug, slug, heading: '', text: '' }
    let fence = false
    for (const line of part.split('\n').slice(1)) {
      if (line.startsWith('```')) {
        fence = !fence
        continue
      }
      const h = fence ? null : /^(#{1,6}) (.+)$/.exec(line)
      if (!h) {
        at.text += line + '\n'
        continue
      }
      if (h[1] === '#') at.page = h[2]!
      else {
        out.push(at)
        at = { page: at.page, slug, heading: h[2]!.replaceAll('`', ''), text: '' }
      }
    }
    out.push(at)
  }
  return out
}

export interface Hit {
  href: string
  page: string
  heading: string
  /** The words around the first match, with the match in the middle entry. */
  excerpt: [string, string, string]
}

export function search(passages: Passage[], input: string, limit = 12): Hit[] {
  const words = input.toLowerCase().split(/\s+/).filter(Boolean)
  if (!words.length) return []
  const scored: { p: Passage; score: number }[] = []
  for (const p of passages) {
    const [title, body] = [`${p.heading || p.page}`.toLowerCase(), p.text.toLowerCase()]
    if (!words.every((w) => title.includes(w) || body.includes(w) || p.page.toLowerCase().includes(w))) continue
    const score = words.reduce((n, w) => n + (title.split(/\W+/).includes(w) ? 8 : title.includes(w) ? 4 : 0) + Math.min(3, body.split(w).length - 1), p.heading ? 0 : 1)
    scored.push({ p, score })
  }
  return scored.sort((a, b) => b.score - a.score).slice(0, limit).map(({ p }) => ({
    href: `/docs/${p.slug}${p.heading ? `#${slugOf(p.heading)}` : ''}`,
    page: p.page, heading: p.heading, excerpt: excerpt(p.text, words),
  }))
}

function excerpt(text: string, words: string[]): [string, string, string] {
  const flat = text.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1').replace(/[`*|]|-{3,}/g, ' ').replace(/\s+/g, ' ').trim()
  const lower = flat.toLowerCase()
  const word = words.find((w) => lower.includes(w))
  if (!word) return [flat.slice(0, 110), '', '']
  const at = lower.indexOf(word)
  const from = at < 40 ? 0 : flat.indexOf(' ', at - 40) + 1
  return [flat.slice(Math.min(from, at), at), flat.slice(at, at + word.length), flat.slice(at + word.length, at + word.length + 80)]
}
