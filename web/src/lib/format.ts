const plain = new Intl.NumberFormat('en-US', { maximumFractionDigits: 2 })
const compact = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 })

export const count = (n: number) => (Math.abs(n) >= 1e5 ? compact.format(n) : plain.format(n))
export const full = (n: number) => n.toLocaleString('en-US', { maximumFractionDigits: 6 })

export const number = (n: number) => {
  if (!Number.isFinite(n)) return String(n)
  const abs = Math.abs(n)
  if (abs >= 1e5) return compact.format(n)
  if (abs >= 100 || Number.isInteger(n)) return new Intl.NumberFormat('en-US', { maximumFractionDigits: abs >= 100 ? 1 : 0 }).format(n)
  return String(+n.toPrecision(3))
}

export function bytes(n: number): string {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000
    i++
  }
  return `${n >= 100 || i === 0 ? Math.round(n) : +n.toFixed(1)} ${units[i]}`
}

export const percent = (x: number) => (x > 0 && x < 0.01 ? '<1%' : `${Math.round(x * 100)}%`)
export const plural = (n: number, one: string, many = `${one}s`) => `${count(n)} ${n === 1 ? one : many}`

export function cell(v: unknown): string {
  if (v === null || v === undefined) return ''
  if (typeof v === 'number') return number(v)
  return typeof v === 'object' ? JSON.stringify(v) : String(v)
}
