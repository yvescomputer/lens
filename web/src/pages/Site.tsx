import { Wordmark } from '../brand'
import { A } from '../router'
import { ThemePicker } from '../ui/ThemePicker'
import './site.css'

export const REPO = 'https://github.com/yvescomputer/lens'

export function SiteHead({ page }: { page?: 'docs' }) {
  return (
    <header className="site-head">
      <a className="btn skip" href="#main">Skip to the content</a>
      <A href="/" className="site-logo" aria-label="Lens, start page"><Wordmark height={26} title="" /></A>
      <nav aria-label="Site">
        <A href="/#pricing">Pricing</A>
        <A href="/docs" aria-current={page === 'docs' ? 'page' : undefined}>Docs</A>
        <a href={REPO}>Source</a>
        <A href="/app">Sign in</A>
      </nav>
    </header>
  )
}

export function SiteFoot() {
  return (
    <footer className="site-foot">
      <p>Lens is source available: free to self-host for personal projects, companies need a licence, and nobody may resell it as a hosted service.</p>
      <nav aria-label="More">
        <A href="/docs">Docs</A>
        <a href={REPO}>GitHub</a>
        <a href={`${REPO}/blob/main/LICENSE`}>Licence</a>
        <A href="/docs/terms">Terms</A>
        <A href="/docs/privacy">Privacy</A>
        <A href="/docs/security">Security</A>
        <A href="/docs/self-hosting">Self-hosting</A>
        <a href="/llms.txt">llms.txt</a>
        <a href="/openapi.json">OpenAPI</a>
      </nav>
      <ThemePicker />
    </footer>
  )
}
