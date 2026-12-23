import { Lexer, type Token, type Tokens } from 'marked'
import { Fragment, useMemo, type ReactNode } from 'react'
import { highlight } from '../lql/lex'
import { A } from '../router'
import { CopyButton } from '../ui'

export interface Heading {
  id: string
  text: string
  depth: number
}

/** The same rule as GitHub, so links work in both places. */
export const slugOf = (heading: string) => heading.toLowerCase().replace(/[^a-z0-9 _-]/g, '').replaceAll(' ', '-')

const plain = (tokens: Token[]): string => tokens.map((t) => ('tokens' in t && t.tokens ? plain(t.tokens) : 'text' in t ? String(t.text) : '')).join('')

export function headings(tokens: Token[]): Heading[] {
  return tokens.filter((t) => t.type === 'heading').map((t) => {
    const text = plain((t as Tokens.Heading).tokens)
    return { id: slugOf(text), text, depth: (t as Tokens.Heading).depth }
  })
}

export const parse = (text: string) => Lexer.lex(text)

/** Turns markdown tokens into elements. HTML in the text stays text, so nothing in it can run. */
export function Markdown({ tokens }: { tokens: Token[] }) {
  return <>{tokens.map((t, i) => <Fragment key={i}>{block(t)}</Fragment>)}</>
}

function block(t: Token): ReactNode {
  switch (t.type) {
    case 'heading': {
      const h = t as Tokens.Heading
      const Tag = `h${h.depth}` as 'h2'
      const id = slugOf(plain(h.tokens))
      return <Tag id={id}>{inline(h.tokens)}{h.depth > 1 && <a className="anchor" href={`#${id}`} aria-label={`Link to ${plain(h.tokens)}`}>#</a>}</Tag>
    }
    case 'paragraph':
      return <p>{inline((t as Tokens.Paragraph).tokens)}</p>
    case 'text':
      return inline((t as Tokens.Text).tokens ?? [t])
    case 'code':
      return <CodeBlock text={(t as Tokens.Code).text} lang={(t as Tokens.Code).lang ?? ''} />
    case 'blockquote':
      return <blockquote><Markdown tokens={(t as Tokens.Blockquote).tokens} /></blockquote>
    case 'list': {
      const l = t as Tokens.List
      const items = l.items.map((item, i) => <li key={i}><Markdown tokens={item.tokens} /></li>)
      return l.ordered ? <ol start={Number(l.start) || 1}>{items}</ol> : <ul>{items}</ul>
    }
    case 'table': {
      const { header, rows, align } = t as Tokens.Table
      const cls = (i: number) => (align[i] === 'right' ? 'right' : undefined)
      return (
        <div className="scroll-x" tabIndex={0} role="group" aria-label={`Table: ${header.map((c) => plain(c.tokens)).filter(Boolean).join(', ')}`}>
          <table>
            <thead><tr>{header.map((c, i) => <th key={i} scope="col" className={cls(i)}>{inline(c.tokens)}</th>)}</tr></thead>
            <tbody>{rows.map((r, y) => <tr key={y}>{r.map((c, i) => <td key={i} className={cls(i)}>{inline(c.tokens)}</td>)}</tr>)}</tbody>
          </table>
        </div>
      )
    }
    case 'hr':
      return <hr />
    case 'space':
    case 'def':
      return null
    default:
      return t.raw
  }
}

function inline(tokens: Token[]): ReactNode {
  return tokens.map((t, i) => <Fragment key={i}>{span(t)}</Fragment>)
}

function span(t: Token): ReactNode {
  switch (t.type) {
    case 'text': {
      const x = t as Tokens.Text
      return x.tokens ? inline(x.tokens) : x.text
    }
    case 'strong':
      return <strong>{inline((t as Tokens.Strong).tokens)}</strong>
    case 'em':
      return <em>{inline((t as Tokens.Em).tokens)}</em>
    case 'del':
      return <del>{inline((t as Tokens.Del).tokens)}</del>
    case 'codespan':
      return <code>{(t as Tokens.Codespan).text}</code>
    case 'link': {
      const { href, tokens } = t as Tokens.Link
      if (href.startsWith('/')) return <A href={href}>{inline(tokens)}</A>
      return /^(https?:|mailto:|#)/.test(href) ? <a href={href}>{inline(tokens)}</a> : inline(tokens)
    }
    case 'br':
      return <br />
    case 'escape':
      return (t as Tokens.Escape).text
    default:
      return t.raw
  }
}

function CodeBlock({ text, lang }: { text: string; lang: string }) {
  const spans = useMemo(() => (lang === 'lql' ? highlight(text) : undefined), [text, lang])
  return (
    <div className="code has-copy">
      <pre tabIndex={0}><code className={spans && 'lql'}>{spans ? spans.map((s, i) => <span key={i} className={s.cls}>{s.text}</span>) : text}</code></pre>
      <CopyButton text={text} />
    </div>
  )
}
