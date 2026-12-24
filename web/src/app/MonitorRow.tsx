import { api, type CompareOp, type Monitor } from '../api'
import { Mini } from '../charts/Mini'
import { full, number } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { ago } from '../lib/time'
import { A } from '../router'
import { copy } from '../ui'
import { monitorPrompt } from './ask'
import './monitors.css'

export const OPS: [CompareOp, string][] = [['>', 'above'], ['>=', 'at or above'], ['<', 'below'], ['<=', 'at or below'], ['==', 'exactly']]
export const opWord = (op: CompareOp) => OPS.find(([o]) => o === op)![1]
export const STATES: Record<Monitor['state'], string> = { firing: 'Firing', ok: 'OK', error: 'Check failed', pending: 'Not checked yet' }

export function State({ m }: { m: Monitor }) {
  if (!m.enabled) return <span className="state off">Paused</span>
  return <span className={`state ${m.state}`}>{STATES[m.state]}</span>
}

const ORDER = { firing: 0, error: 1, pending: 2, ok: 3 }
/** What needs a person first. */
export const byUrgency = (list: Monitor[]) => [...list].sort((a, b) => Number(b.enabled) - Number(a.enabled) || ORDER[a.state] - ORDER[b.state] || a.name.localeCompare(b.name))

/** One monitor with its latest checks. `curve` is off in long lists, because every curve is a request. */
export function MonitorRow({ m, curve = true }: { m: Monitor; curve?: boolean }) {
  const history = useLoad(curve ? `${m.id} ${m.last_checked_at}` : null, (s) => api.monitorHistory(m.id, s))
  const values = (history.data ?? []).slice(0, 90).map((c) => c.value).reverse()
  return (
    <li className="monitor-row">
      <State m={m} />
      <div>
        <A href={`/app/monitors/${m.id}`}><b>{m.name}</b></A>
        <span className="dim">{m.state === 'error' && m.last_error ? m.last_error : <>alerts {opWord(m.op)} {full(m.threshold)} in {m.window}{m.state === 'firing' && m.state_since ? `, began ${ago(m.state_since)}` : ''}</>}</span>
      </div>
      <span className="monitor-curve">{curve && <Mini values={values} threshold={m.op === '==' ? undefined : { value: m.threshold, below: m.op.startsWith('<') }} />}</span>
      <span className="monitor-value"><b>{m.last_value === null ? '-' : number(m.last_value)}</b> <span className="dim">{m.last_checked_at ? ago(m.last_checked_at) : ''}</span></span>
      {m.enabled && m.state === 'firing' && <button type="button" className="btn small" onClick={() => copy(monitorPrompt(m), 'Prompt copied. Paste it to your agent')}>Ask your agent why</button>}
    </li>
  )
}
