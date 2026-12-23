import { beforeAll, expect, test, vi } from 'vitest'

let safePath: (to: string | null, fallback?: string) => string
beforeAll(async () => {
  vi.stubGlobal('location', { origin: 'https://lens.example.com' })
  vi.stubGlobal('addEventListener', () => {})
  ;({ safePath } = await import('./router'))
})

test('keeps ?next= on this site', () => {
  expect(safePath('/app/explore?q=x')).toBe('/app/explore?q=x')
  for (const bad of ['//evil.example', '/\\evil.example', 'https://evil.example/app', 'javascript:alert(1)', 'app', '/\t/evil.example', '/.//evil.example', '/app/..//evil.example', '', null]) expect(safePath(bad), String(bad)).toBe('/app')
})
