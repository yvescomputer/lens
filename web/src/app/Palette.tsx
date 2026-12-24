import { useMemo, useState } from 'react'
import { api } from '../api'
import { exploreLink } from '../explore/state'
import { useLoad } from '../lib/hooks'
import { setTheme, stored, theme } from '../lib/theme'
import { oneLine, sourceText } from '../lql/edit'
import { navigate } from '../router'
import { Dialog } from '../ui'
import { recents } from './AppExplore'
import { SETTINGS } from './settings-pages'
import { useSession } from './session'

interface Command {
  group: string
  name: string
  run: () => void
}

const go = (group: string, name: string, to: string): Command => ({ group, name, run: () => navigate(to) })

export default function Palette({ onClose, onHelp }: { onClose: () => void; onHelp: () => void }) {
  const { org, manages } = useSession()
  const [text, setText] = useState('')
  const [at, setAt] = useState(0)
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const saved = useLoad('saved', (s) => api.saved(s))
  const dashboards = useLoad('dashboards', (s) => api.dashboards(s))
  const monitors = useLoad('monitors', (s) => api.monitors(s))

  const all = useMemo<Command[]>(() => [
    go('Page', 'Now', '/app/now'),
    go('Page', 'Explore', '/app/explore'),
    go('Page', 'Dashboards', '/app/dashboards'),
    go('Page', 'Monitors', '/app/monitors'),
    go('Page', 'Datasets', '/app/datasets'),
    go('Page', 'Connect an app', '/app/connect/app'),
    go('Page', 'Connect an agent', '/app/connect/agent'),
    ...SETTINGS.map(([key, name]) => go('Settings', name, `/app/settings/${key}`)),
    go('Page', 'Docs', '/docs'),
    ...(datasets.data ?? []).map((d) => go('Logs in', d.name, exploreLink({ q: sourceText(d.name) }))),
    ...(datasets.data ?? []).map((d) => go('Errors in', d.name, exploreLink({ q: `${sourceText(d.name)}\n| where level == "error"`, range: { rel: '24h' } }))),
    ...(dashboards.data ?? []).map((d) => go('Dashboard', d.name, `/app/dashboards/${d.id}`)),
    ...(monitors.data ?? []).map((m) => go(m.state === 'firing' ? 'Firing' : 'Monitor', m.name, `/app/monitors/${m.id}`)),
    ...(saved.data ?? []).map((s) => go('Saved', s.name, exploreLink({ q: s.query, range: { rel: s.range } }))),
    ...recents(org.id).map((q) => go('Recent', oneLine(q), exploreLink({ q }))),
    ...(manages ? [go('New', 'Monitor', '/app/monitors/new')] : []),
    { group: 'Do', name: theme() === 'dark' ? 'Use the light theme' : 'Use the dark theme', run: () => setTheme(theme() === 'dark' ? 'light' : 'dark') },
    { group: 'Do', name: 'Show keyboard shortcuts', run: onHelp },
  ], [datasets.data, dashboards.data, monitors.data, saved.data, org.id, manages, onHelp])

  const words = text.toLowerCase().split(/\s+/).filter(Boolean)
  const hits = all.filter((c) => words.every((w) => `${c.group} ${c.name}`.toLowerCase().includes(w))).slice(0, 40)
  const search = text.trim() && datasets.data?.[0]
    ? [go('Search logs for', text.trim(), exploreLink({ q: `${sourceText(stored(`lens.dataset.${org.id}`) ?? datasets.data[0].name)}\n| search ${JSON.stringify(text.trim())}`, range: { rel: '24h' } }))]
    : []
  const list = [...hits, ...search]
  const chosen = Math.min(at, list.length - 1)
  const run = (c?: Command) => {
    if (!c) return
    onClose()
    c.run()
  }
  return (
    <Dialog title="Go to" onClose={onClose}>
      <input
        className="input"
        role="combobox"
        aria-label="Page, dataset, dashboard, saved query or text to search"
        aria-expanded="true"
        aria-controls="palette"
        aria-activedescendant={`palette-${chosen}`}
        autoFocus
        autoComplete="off"
        spellCheck={false}
        placeholder="A page, a dataset, a dashboard, or text to search"
        value={text}
        onChange={(e) => {
          setText(e.target.value)
          setAt(0)
        }}
        onKeyDown={(e) => {
          const d = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0
          if (d) {
            e.preventDefault()
            const next = (chosen + d + list.length) % list.length
            setAt(next)
            document.getElementById(`palette-${next}`)?.scrollIntoView({ block: 'nearest' })
          } else if (e.key === 'Enter') {
            e.preventDefault()
            run(list[chosen])
          }
        }}
      />
      <ul id="palette" className="palette" role="listbox" aria-label="Results">
        {list.map((c, i) => (
          <li key={`${c.group}${c.name}${i}`} id={`palette-${i}`} role="option" aria-selected={i === chosen} onMouseMove={() => i !== chosen && setAt(i)} onClick={() => run(c)}>
            <span className="dim">{c.group}</span> <span>{c.name}</span>
          </li>
        ))}
        {!list.length && <li className="dim">Nothing has this name.</li>}
      </ul>
    </Dialog>
  )
}
