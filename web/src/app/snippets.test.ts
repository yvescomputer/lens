import { expect, test } from 'vitest'
import { AGENTS, APPS } from './snippets'

const target = { origin: 'https://logs.example.com', token: 'lens_abc', dataset: 'web' }

test('every app snippet carries the token and the address of this server', () => {
  for (const app of APPS) {
    const all = app.steps(target).map(([, code]) => code).join('\n')
    expect(all, app.id).toContain('lens_abc')
    expect(all, app.id).toContain('https://logs.example.com')
    expect(all, app.id).not.toContain('lens.yves.computer')
  }
})

test('agent snippets point at the MCP server and only carry a token when there is one', () => {
  for (const agent of AGENTS) {
    const all = agent.steps({ ...target, token: '' }).map(([, code]) => code).join('\n')
    expect(all, agent.id).toContain('https://logs.example.com/mcp')
    expect(all, agent.id).not.toMatch(/Bearer|LENS_TOKEN/)
  }
  const cursor = AGENTS.find((a) => a.id === 'cursor')!.steps(target).at(-1)![1]
  expect(JSON.parse(cursor)).toMatchObject({ mcpServers: { lens: { headers: { Authorization: 'Bearer ${env:LENS_TOKEN}' } } } })
})
