import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { mockServer } from './dev/plugin'

// LENS_SERVER=http://127.0.0.1:8080 pnpm dev uses a real server instead of the mock.
const server = process.env.LENS_SERVER

const proxy = server
  ? Object.fromEntries(
      ['^/v1/', '^/oauth/(?!consent)', '^/docs/.*\\.md$', '^/llms', '^/skill\\.md$', '^/openapi\\.json$', '^/mcp', '^/healthz'].map((path) => [
        path,
        { target: server, headers: { origin: process.env.LENS_ORIGIN ?? server } },
      ]),
    )
  : undefined

export default defineConfig({
  plugins: [react(), ...(server ? [] : [mockServer()])],
  server: { host: '127.0.0.1', port: 5173, proxy },
  preview: { host: '127.0.0.1', port: 4173, proxy },
  build: {
    target: 'es2023',
    // The CSP allows data: URLs for images only, so nothing is inlined.
    assetsInlineLimit: 0,
    reportCompressedSize: true,
  },
})
