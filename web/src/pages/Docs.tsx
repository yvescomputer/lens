import { useEffect, useMemo, useState } from 'react'
import { api } from '../api'
import { Loupe } from '../brand'
import { useKeys, useLoad, useMedia, useTitle } from '../lib/hooks'
import { A, navigate } from '../router'
import { Problem } from '../ui'
import { readIndex, readPassages, search, type DocSection } from './docs-index'
import { headings, Markdown, parse, type Heading } from './markdown'
import { SiteFoot, SiteHead } from './Site'
import './docs.css'

const FIRST = 'quickstart'

export default function Docs({ slug }: { slug: string }) {
  const name = slug.replace(/\.md$/, '') || FIRST
  const index = useLoad('docs', async (s) => readIndex(await api.text('/llms.txt', s)))
  const page = useLoad(name, (s) => api.text(`/docs/${encodeURIComponent(name)}.md`, s))
  const tokens = useMemo(() => (page.data === undefined ? undefined : parse(page.data)), [page.data])
  const heads = useMemo(() => (tokens ? headings(tokens) : []), [tokens])
  useTitle(heads[0]?.depth === 1 ? heads[0].text : 'Docs')

  // The browser looks for the anchor before the page has arrived.
  useEffect(() => {
    if (tokens && location.hash) document.getElementById(decodeURIComponent(location.hash.slice(1)))?.scrollIntoView()
  }, [tokens])

  const all = index.data?.flatMap((s) => s.pages) ?? []
  const at = all.findIndex((p) => p.slug === name)
  const [before, after] = [all[at - 1], at < 0 ? undefined : all[at + 1]]
  return (
    <>
      <SiteHead page="docs" />
      <div className="docs">
        <Side sections={index.data ?? []} current={name} heads={heads.filter((h) => h.depth === 2)} />
        <main id="main" tabIndex={-1}>
          {page.error?.status === 404 ? (
            <div className="docs-missing">
              <Loupe mood="asleep" size={104} />
              <h1>There is no page “{name}”</h1>
              <p>Pick one from the list, or search.</p>
            </div>
          ) : page.error ? <Problem error={page.error} /> : tokens && (
            <>
              <article className="prose"><Markdown tokens={tokens} /></article>
              <nav className="docs-next" aria-label="Next pages">
                {before && <A href={`/docs/${before.slug}`}><span>Before</span>{before.title}</A>}
                {after && <A href={`/docs/${after.slug}`}><span>Next</span>{after.title}</A>}
                <a href={`/docs/${name}.md`}><span>For agents</span>This page as Markdown</a>
              </nav>
            </>
          )}
        </main>
      </div>
      <SiteFoot />
    </>
  )
}

function Side({ sections, current, heads }: { sections: DocSection[]; current: string; heads: Heading[] }) {
  const [words, setWords] = useState('')
  const [wanted, setWanted] = useState(false)
  const phone = useMedia('(max-width: 860px)')
  const [open, setOpen] = useState(false)
  const full = useLoad(wanted ? 'full' : null, async (s) => readPassages(await api.text('/llms-full.txt', s)))
  const hits = useMemo(() => (full.data ? search(full.data, words) : []), [full.data, words])
  useKeys({ '/': () => document.getElementById('docs-search')?.focus() })
  useEffect(() => {
    setWords('')
    setOpen(false)
  }, [current])
  const go = (href: string) => {
    setWords('')
    navigate(href)
    const id = href.split('#')[1]
    if (id) document.getElementById(id)?.scrollIntoView()
  }
  const list = sections.map((s) => (
    <section key={s.name}>
      <h2>{s.name}</h2>
      <ul>
        {s.pages.map((p) => (
          <li key={p.slug}>
            <A href={`/docs/${p.slug}`} aria-current={p.slug === current ? 'page' : undefined}>{p.title}</A>
            {p.slug === current && !phone && heads.length > 1 && <ul>{heads.map((h) => <li key={h.id}><a href={`#${h.id}`}>{h.text}</a></li>)}</ul>}
          </li>
        ))}
      </ul>
    </section>
  ))
  return (
    <aside className="docs-side">
      <form
        role="search"
        onSubmit={(e) => {
          e.preventDefault()
          if (hits[0]) go(hits[0].href)
        }}
      >
        <label className="sr" htmlFor="docs-search">Search the docs</label>
        <input id="docs-search" className="input" type="search" placeholder="Search the docs" autoComplete="off" value={words} onFocus={() => setWanted(true)} onChange={(e) => setWords(e.target.value)} onKeyDown={(e) => e.key === 'Escape' && setWords('')} />
      </form>
      {words.trim() ? (
        <div className="docs-hits">
          <p className="sr" role="status">{full.data ? `${hits.length} results` : 'Loading'}</p>
          <Problem error={full.error} />
          {full.data && !hits.length && <p>Nothing about “{words.trim()}”.</p>}
          <ul>
            {hits.map((h) => (
              <li key={h.href}>
                <A href={h.href} onClick={(e) => { if (e.metaKey || e.ctrlKey || e.shiftKey) return; e.preventDefault(); go(h.href) }}>
                  <b>{h.heading || h.page}</b>{h.heading && <span className="dim"> {h.page}</span>}
                  <span className="docs-excerpt">{h.excerpt[0]}<mark>{h.excerpt[1]}</mark>{h.excerpt[2]}</span>
                </A>
              </li>
            ))}
          </ul>
        </div>
      ) : phone ? (
        <>
          <button type="button" className="btn docs-all" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? 'Hide the list of pages' : 'All pages'}</button>
          {open && <nav aria-label="Docs">{list}</nav>}
        </>
      ) : <nav aria-label="Docs">{list}</nav>}
    </aside>
  )
}
