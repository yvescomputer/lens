import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { api, type Me, type Org } from '../api'
import { Loupe } from '../brand'
import { useLoad } from '../lib/hooks'
import { store, stored } from '../lib/theme'
import { navigate } from '../router'
import { Problem } from '../ui'

export interface Session {
  me: Me
  org: Org
  /** Members may read and send logs, but not change dashboards, monitors, datasets or people. */
  manages: boolean
  switchOrg: (id: string) => void
  reload: () => void
}

const Context = createContext<Session | null>(null)
export const useSession = () => useContext(Context)!

export const toLogin = () => navigate(`/login?next=${encodeURIComponent(location.pathname + location.search)}`, { replace: true })

/** Loads who is signed in, or sends them to the sign-in page. */
export function SessionGate({ children }: { children: ReactNode }) {
  api.onSignedOut = toLogin
  const { data: me, error, reload } = useLoad('me', (s) => api.me(s))
  // Mails and shared links name the organisation they are about.
  const [linked, setLinked] = useState(() => new URLSearchParams(location.search).get('org'))
  const [wanted, setWanted] = useState(() => stored('lens.org'))
  const named = me?.orgs.find((o) => o.id === linked)?.id
  useEffect(() => {
    if (named) store('lens.org', named)
  }, [named])
  if (error && error.status !== 401) {
    return (
      <main className="centre">
        <Loupe mood="alert" size={96} />
        <Problem error={error} />
        <button type="button" className="btn" onClick={reload}>Try again</button>
      </main>
    )
  }
  if (!me) return <p className="sr" role="status">Loading</p>
  const org = me.orgs.find((o) => o.id === (named ?? wanted)) ?? me.orgs[0]
  if (!org) {
    return (
      <main className="centre">
        <Loupe mood="asleep" size={96} />
        <h1>No organisation</h1>
        <p>You left your last organisation. Ask a colleague for an invite, or sign up with another address.</p>
        <button type="button" className="btn" onClick={() => api.logout().then(() => navigate('/login'))}>Sign out</button>
      </main>
    )
  }
  api.org = org.id
  const session: Session = {
    me,
    org,
    manages: org.role !== 'member',
    reload,
    switchOrg: (id) => {
      store('lens.org', id)
      navigate('/app')
      setLinked(null)
      setWanted(id)
    },
  }
  return <Context value={session} key={org.id}>{children}</Context>
}
