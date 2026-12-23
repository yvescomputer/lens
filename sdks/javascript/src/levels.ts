import type { Level } from './client.js'

const NAMES: Record<string, Level> = {
  trace: 'trace', silly: 'trace', verbose: 'trace',
  debug: 'debug',
  info: 'info', http: 'info', notice: 'info', log: 'info',
  warn: 'warn', warning: 'warn',
  error: 'error', err: 'error',
  fatal: 'fatal', crit: 'fatal', critical: 'fatal', alert: 'fatal', emerg: 'fatal', panic: 'fatal',
}

/** Maps other loggers' level names, and pino's numbers, to a Lens level. */
export function toLevel(level: unknown): Level {
  if (typeof level === 'number') {
    if (level < 20) return 'trace'
    if (level < 30) return 'debug'
    if (level < 40) return 'info'
    if (level < 50) return 'warn'
    return level < 60 ? 'error' : 'fatal'
  }
  return NAMES[String(level).toLowerCase()] ?? 'info'
}
