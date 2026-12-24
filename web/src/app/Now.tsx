import { useState } from 'react'
import { api, type Dataset, type Setup } from '../api'
import { Loupe } from '../brand'
import { patternRegex } from '../explore/builder'
import { Differences } from '../explore/Compare'
import { Histogram } from '../explore/Histogram'
import { PatternRow } from '../explore/Patterns'
import { exploreLink } from '../explore/state'
import { QueryEdit } from '../explore/value'
import { count, percent } from '../lib/format'
import { useInterval, useLoad, useTitle } from '../lib/hooks'
import { store, stored } from '../lib/theme'
import { duration, span, type Range } from '../lib/time'
import { addCondition, append, literal, sourceText } from '../lql/edit'
import { A, navigate, useSearch } from '../router'
import { copy, Problem, Select, Tabs } from '../ui'
import { prompts } from './ask'
import { byUrgency, MonitorRow } from './MonitorRow'
import { jumped, sentence, servicesOf, totals, verdict, type Service } from './now'
import { useSession } from './session'
import './now.css'

type Length = '1h' | '24h'

/** The start page: is something wrong, what is new, and what to ask about it. */
export default function Now({ datasets }: { datasets: Dataset[] }) {
  const { org, manages } = useSession()
  const rel: Length = new URLSearchParams(useSearch()).get('range') === '24h' ? '24h' : '1h'
  const unit = rel === '1h' ? 'hour' : 'day'
  const [picked, setPicked] = useState(() => stored(`lens.dataset.${org.id}`))
  const full = datasets.filter((d) => d.stats?.events)
  const newest = [...full].sort((a, b) => (b.stats?.last_event ?? '').localeCompare(a.stats?.last_event ?? ''))[0]
  const dataset = (full.find((d) => d.name === picked) ?? newest)!.name
  const q = sourceText(dataset)
  const [turn, setTurn] = useState(0)
  useInterval(() => setTurn((t) => t + 1), 60_000)

  const range: Range = { rel }
  const state = useLoad(JSON.stringify([dataset, rel, turn]), async (signal) => {
    const end = Date.now()
    const size = duration(rel)
    const [start, before] = [end - size, end - 2 * size].map((t) => new Date(t).toISOString()) as [string, string]
    const query = append(q, 'summarize events = count(), errors = countif(level in ("error", "fatal")), p95 = percentile(duration_ms, 95) by service\n| sort by events desc\n| take 50')
    const [now, old, change] = await Promise.all([
      api.query({ query, start, end: new Date(end).toISOString() }, signal),
      api.query({ query, start: before, end: start }, signal),
      api.compare({ dataset, start, end: new Date(end).toISOString(), baseline_start: before, baseline_end: start, limit: 20 }, signal),
    ])
    return { dataset, rel, start, services: servicesOf(now, old), change }
  })
  const monitors = useLoad('monitors', (s) => api.monitors(s))
  useInterval(monitors.reload, 30_000)
  const setups = useLoad('setups', (s) => api.setups(s))

  // While another dataset or length loads, the old numbers would be about the wrong thing.
  const data = state.data?.dataset === dataset && state.data.rel === rel ? state.data : undefined
  const t = data && totals(data.services)
  const compared = !!t?.eventsBefore
  const fresh = compared ? (data?.change.new_patterns ?? []) : []
  // The levels are in the chart already.
  const differences = compared ? (data?.change.differences ?? []).filter((d) => d.field !== 'level').slice(0, 6) : []
  const v = t && monitors.data ? verdict(t, monitors.data, fresh) : undefined
  useTitle(v?.title.replace(/\.$/, '') ?? 'Now')

  const open = (query: string) => navigate(exploreLink({ q: query, range }))
  const urgent = byUrgency(monitors.data ?? []).filter((m) => m.enabled && (m.state === 'firing' || m.state === 'error'))
  const watching = (monitors.data ?? []).filter((m) => m.enabled).length

  return (
    <div className="page now">
      <div className="now-head" aria-live="polite">
        <div>
          <h1 className={v?.bad ? 'now-title bad' : 'now-title'}>{v ? <>{v.title.slice(0, -1)}<i>.</i></> : <span className="dim">Looking.</span>}</h1>
          <p className="now-line">{t ? sentence(t, unit) : ' '}</p>
        </div>
        <Loupe mood={v?.mood ?? 'searching'} size={112} />
      </div>
      <Problem error={state.error ?? monitors.error} />
      <div className="now-bar">
        {full.length > 1 && (
          <Select label="Dataset" hideLabel className="small" value={dataset} options={full.map((d) => d.name)} onChange={(e) => {
            setPicked(e.target.value)
            store(`lens.dataset.${org.id}`, e.target.value)
          }} />
        )}
        <Tabs<Length> label="Length of time" value={rel} options={[['1h', 'Hour'], ['24h', 'Day']]} onChange={(r) => navigate(r === '1h' ? '/app/now' : `/app/now?range=${r}`, { keepScroll: true })} />
        <A className="right" href={exploreLink({ q, range })}>Open in Explore</A>
      </div>
      <Histogram source={api} q={q} range={range} turn={turn} live={false} height={150} onTotal={nothing} onZoom={(a, b) => navigate(exploreLink({ q, range: { start: new Date(a).toISOString(), end: new Date(b).toISOString() } }))} />

      {urgent.length > 0 && (
        <section className="section">
          <h2>Needs a look</h2>
          <ul className="rows monitor-rows">{urgent.map((m) => <MonitorRow key={m.id} m={m} />)}</ul>
        </section>
      )}

      {fresh.length > 0 && (
        <section className="section">
          <h2>New messages this {unit}</h2>
          <ol className="patterns">
            {fresh.slice(0, 6).map((p) => <PatternRow key={p.template} p={p} onPick={() => open(addCondition(q, `message matches regex ${literal(patternRegex(p.template))}`))} />)}
          </ol>
        </section>
      )}

      <Ask dataset={dataset} rel={rel} unit={unit} start={data?.start} monitors={watching} setup={setups.data?.find((s) => s.app === dataset && s.questions.length)} known={!!monitors.data} />

      {data && data.services.length > 0 && <Services list={data.services} compared={compared} unit={unit} onOpen={(name) => open(append(q, `where service == ${literal(name)}`))} />}

      {differences.length > 0 && (
        <section className="section">
          <h2>Other changes from the {unit} before</h2>
          <QueryEdit value={{ q, run: open }}><Differences list={differences} /></QueryEdit>
          <p className="after-code"><A href={exploreLink({ q, range, tab: 'compare' })}>See all changes</A></p>
        </section>
      )}

      {monitors.data && watching === 0 && manages && (
        <section className="section">
          <h2>No monitors are watching this</h2>
          <p>A monitor emails you when a number crosses a limit. Your agent can set one up, or you can create one yourself.</p>
          <A className="btn" href="/app/monitors/new">Create a monitor</A>
        </section>
      )}
    </div>
  )
}

const nothing = () => {}

function Ask({ dataset, rel, unit, start, monitors, setup, known }: { dataset: string; rel: Length; unit: string; start?: string; monitors: number; setup?: Setup; known: boolean }) {
  if (!start || !known) return null
  return (
    <section className="section">
      <h2>Ask your agent</h2>
      <ul className="asks">
        {prompts(dataset, unit, start, monitors).map((p) => (
          <li key={p.name}><button type="button" onClick={() => copy(p.text, 'Prompt copied. Paste it to your agent')}><b>{p.name}</b><span>Copy prompt</span></button></li>
        ))}
        {setup?.questions.map((x) => (
          <li key={x.ask}><A href={exploreLink({ q: x.query, range: { rel: rel === '1h' ? '24h' : '7d' } })}><b>{x.ask}</b><span>Run</span></A></li>
        ))}
      </ul>
      <p className="asks-note">Connect your agent to the Lens MCP server once to run these. <A href="/app/connect/agent">Connect an agent</A></p>
    </section>
  )
}

function Services({ list, compared, unit, onOpen }: { list: Service[]; compared: boolean; unit: string; onOpen: (name: string) => void }) {
  const timed = list.some((s) => s.p95 !== null)
  const most = Math.max(...list.map((s) => s.events), 1)
  return (
    <section className="section">
      <h2>Services</h2>
      <div className="scroll-x">
        <table className="table mono services">
          <thead>
            <tr>
              <th scope="col">Service</th><th scope="col" className="right">Events</th><th scope="col" className="right">Errors</th>
              {compared && <th scope="col" className="right was">Errors before</th>}
              {timed && <th scope="col" className="right"><abbr title="95 of 100 are faster than this">p95</abbr></th>}
              {timed && compared && <th scope="col" className="right was">p95 before</th>}
            </tr>
          </thead>
          <tbody>
            {list.map((s) => {
              const worse = compared && jumped(s.errors, s.before?.errors ?? 0)
              const slower = s.p95 !== null && !!s.before?.p95 && s.p95 > s.before.p95 * 1.5
              return (
                <tr key={s.name} className={s.events ? undefined : 'gone'}>
                  <th scope="row"><button type="button" className="link" onClick={() => onOpen(s.name)}>{s.name || '(no service)'}</button></th>
                  <td className="num"><span className="load" style={{ width: `${(s.events / most) * 100}%` }} />{s.events ? count(s.events) : `none in this ${unit}`}</td>
                  <td className={worse ? 'num hot' : 'num'}>{s.errors ? <>{count(s.errors)} <span className="dim">{percent(s.errors / s.events)}</span></> : '0'}{worse && <span className="sr"> many more than before</span>}</td>
                  {compared && <td className="num dim was">{count(s.before?.errors ?? 0)}</td>}
                  {timed && <td className={slower ? 'num hot' : 'num'}>{s.p95 === null ? '' : span(s.p95)}{slower && <span className="sr"> much slower than before</span>}</td>}
                  {timed && compared && <td className="num dim was">{s.before?.p95 ? span(s.before.p95) : ''}</td>}
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}
