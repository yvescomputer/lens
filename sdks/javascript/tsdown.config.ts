import { defineConfig } from 'tsdown'

export default defineConfig({
  entry: ['src/index.ts', 'src/next.ts', 'src/browser.ts', 'src/console.ts', 'src/pino.ts', 'src/winston.ts', 'src/otel.ts', 'src/convex.ts'],
  format: ['esm', 'cjs'],
  platform: 'neutral',
  deps: { neverBundle: [/^node:/] },
  target: 'es2022',
  dts: true,
  sourcemap: false,
  fixedExtension: true,
})
