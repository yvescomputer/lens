import { expect, test } from 'vitest'
import { pack, search } from './field'
import { setLarge } from './stage'

test('a typed headline breaks where words end', () => {
  expect(setLarge('eu-west', 1000, 500).lines).toEqual(['eu-', 'west'])
  expect(setLarge('timed out', 1000, 500).lines).toEqual(['timed', 'out'])
  expect(setLarge('502', 1000, 500).lines).toEqual(['502'])
  for (const t of ['a', 'version=2.14.0', 'ProviderTimeout happened', 'xxxxxxxxxxxxxxxxxxxxxxxx', ' - ', '...']) {
    const { size, lines } = setLarge(t.trim(), 1000, 500)
    expect(lines.join('').replaceAll(' ', '')).toBe(t.replaceAll(' ', ''))
    expect(size).toBeGreaterThan(60)
    expect(size * 0.93 * lines.length).toBeLessThanOrEqual(501)
  }
})

test('search marks the letters and their line', () => {
  const lit = search(pack(['one Timeout here', 'nothing'], ['x']), 'timeout')
  expect([...lit.slice(2, 13)]).toEqual([90, 90, 255, 255, 255, 255, 255, 255, 255, 90, 90])
  expect(Math.max(...lit.slice(128, 256))).toBe(0)
  expect(search(pack(['a'], ['b']), '').some(Boolean)).toBe(false)
})

test('breaks a word only when nothing else fits', () => {
  expect(setLarge('First log', 250, 280).lines).toEqual(['First', 'log'])
  expect(setLarge('Finishing up', 250, 280, 0.25).lines).toEqual(['Finishing', 'up'])
})
