import type { Connect, Plugin } from 'vite'
import { createMock } from './mock'
import { docsRoutes } from './docs'

// The same policy as internal/api/middleware.go, so a violation shows up before the real server does.
const CSP =
  "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
  "manifest-src 'self'; worker-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

/** Answers the API from memory. Used by `vite dev` and `vite preview`, never part of a build. */
export function mockServer(): Plugin {
  const install = (use: Connect.Server) => {
    use.use(docsRoutes)
    use.use(createMock())
  }
  return {
    name: 'lens-mock',
    configureServer: (s) => install(s.middlewares),
    configurePreviewServer: (s) => {
      s.middlewares.use((_req, res, next) => {
        res.setHeader('Content-Security-Policy', CSP)
        next()
      })
      install(s.middlewares)
    },
  }
}
